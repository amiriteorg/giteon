//go:build lab && load

package lab

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amiriteorg/giteon/internal/apitest"
)

// A worker is one of the people or agents that do the same thing at the same time, each again and again.
type worker func(ctx context.Context, n int) error

// round is what the workers of one way did in one step.
type round struct {
	took   []time.Duration
	failed map[string]int
	time   time.Duration
}

// together lets all workers go on for a while, or until each has done its part. Work that has begun is finished.
func together(t *testing.T, w way, length time.Duration, each int) round {
	t.Helper()
	var (
		mu    sync.Mutex
		all   = round{failed: map[string]int{}}
		wait  sync.WaitGroup
		begin = time.Now()
	)
	for _, work := range w.workers {
		wait.Go(func() {
			for n := 0; time.Since(begin) < length && (each == 0 || n < each) && t.Context().Err() == nil; n++ {
				if w.pause > 0 { // not all at the same moment
					time.Sleep(time.Duration(rand.Float64() * 2 * float64(w.pause)))
				}
				start := time.Now()
				err := work(t.Context(), n)
				took := time.Since(start)
				mu.Lock()
				if err != nil {
					all.failed[err.Error()]++
				} else {
					all.took = append(all.took, took)
				}
				mu.Unlock()
			}
		})
	}
	wait.Wait()
	all.time = time.Since(begin)
	return all
}

func (r *round) add(more round) {
	r.took = append(r.took, more.took...)
	r.time += more.time
	if r.failed == nil {
		r.failed = map[string]int{}
	}
	for why, n := range more.failed {
		r.failed[why] += n
	}
}

func (r *round) at(share float64) time.Duration {
	if len(r.took) == 0 {
		return 0
	}
	slices.Sort(r.took)
	return r.took[min(int(share*float64(len(r.took))), len(r.took)-1)]
}

// way is one of the ways to do the same thing, such as through Giteon and without it.
type way struct {
	name    string
	workers []worker
	each    int           // the most that a worker does in one round, 0 for no limit
	pause   time.Duration // about how long a worker waits before each time
}

var (
	loadRounds = setting("GITEON_LOAD_ROUNDS", 5)
	loadLength = time.Duration(setting("GITEON_LOAD_SECONDS", 6)) * time.Second
)

func setting(name string, usual int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return usual
}

// measure takes turns between the ways, so that whatever else the machine does hits all of them, and writes a line for
// each. It fails if anything failed, and not because something is slow: that depends on the machine.
func measure(t *testing.T, ways ...way) {
	t.Helper()
	for _, w := range ways { // so that everything is warm
		together(t, way{workers: w.workers}, time.Second, 1)
	}
	all := make([]round, len(ways))
	used := make([]map[string]float64, len(ways))
	for range loadRounds {
		for i, w := range ways {
			before := cpu(t)
			all[i].add(together(t, w, loadLength, w.each))
			if used[i] == nil {
				used[i] = map[string]float64{}
			}
			for name, now := range cpu(t) {
				used[i][name] += now - before[name]
			}
		}
	}
	for i, w := range ways {
		r, count := all[i], len(all[i].took)
		ms := func(share float64) string { return fmt.Sprintf("%.0f", float64(r.at(share).Microseconds())/1000) }
		var busy []string
		for _, name := range slices.Sorted(maps.Keys(used[i])) {
			busy = append(busy, fmt.Sprintf("%s %.1f", name, 1000*used[i][name]/float64(max(count, 1))))
		}
		failed := 0
		for why, n := range r.failed {
			failed += n
			t.Errorf("%s: %d times: %s", w.name, n, why)
		}
		t.Logf("| %s | %s | %d | %d | %d | %.1f | %s | %s | %s | %s | %s |", strings.TrimPrefix(t.Name(), "TestLoad/"), w.name, len(w.workers),
			count, failed, float64(count)/r.time.Seconds(), ms(.5), ms(.95), ms(.99), ms(1), strings.Join(busy, ", "))
	}
}

// cpu returns the seconds of processor time that each part has used so far.
func cpu(t *testing.T) map[string]float64 {
	t.Helper()
	parts, script := []string{}, ""
	for _, part := range []string{"postgres", "forgejo", "giteond", "traefik"} {
		id, err := env.docker(t, "inspect", "-f", "{{.Id}}", env.container(part))
		if err != nil {
			continue // the edge can be somebody else's
		}
		id = strings.TrimSpace(id)
		parts = append(parts, part)
		script += "cat /groups/docker/" + id + "/cpu.stat /groups/system.slice/docker-" + id + ".scope/cpu.stat 2>/dev/null | grep usage_usec;"
	}
	// giteond has no shell, so another container looks at the groups of all.
	out, err := env.docker(t, "exec", "giteon-load-look", "sh", "-c", script)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if err != nil || len(lines) != len(parts) {
		t.Fatalf("the processor times of %v are %q: %v", parts, out, err)
	}
	used := map[string]float64{}
	for i, line := range lines {
		n, err := strconv.ParseFloat(strings.TrimPrefix(line, "usage_usec "), 64)
		if err != nil {
			t.Fatalf("the processor time of %s is %q", parts[i], line)
		}
		used[parts[i]] = n / 1e6
	}
	return used
}

// corpus writes a history to a new repository: text that compresses like code, about as large as asked for when packed.
func corpus(t *testing.T, u *user, dir string, megabytes int) {
	t.Helper()
	env.mustGit(t, u, "", "init", "-q", "-b", "main", dir)
	random := rand.New(rand.NewPCG(1, uint64(megabytes)))
	words := make([]string, 4000)
	for i := range words {
		words[i] = strings.ToLower(base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatUint(random.Uint64(), 36))))[:3+random.IntN(8)]
	}
	var stream bytes.Buffer
	const perCommit = 5
	for n := range megabytes * 100 / perCommit { // about 10 kB of each file remain
		fmt.Fprintf(&stream, "commit refs/heads/main\ncommitter Load <load@example.invalid> %d +0000\ndata 8\nchange %d\n", 1_700_000_000+n*600, n%10)
		for range perCommit {
			var file bytes.Buffer
			for file.Len() < 21_000 {
				for range 1 + random.IntN(12) {
					file.WriteString(words[random.IntN(len(words))])
					file.WriteByte(' ')
				}
				file.WriteByte('\n')
			}
			fmt.Fprintf(&stream, "M 100644 inline src/part%d/file%d.txt\ndata %d\n%s\n", random.IntN(40), random.IntN(400), file.Len(), file.Bytes())
		}
	}
	cmd := exec.CommandContext(t.Context(), "git", "fast-import", "--quiet")
	cmd.Dir, cmd.Env, cmd.Stdin = dir, append(os.Environ(), env.gitEnv(t, u)...), &stream
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git fast-import: %v: %s", err, out)
	}
}

// get returns a worker's function that reads an address. Each time it is a new connection, unless keep is a client.
func get(address string, keep *http.Client, header http.Header) worker {
	return func(ctx context.Context, _ int) error {
		c := keep
		if c == nil {
			c = env.client()
			c.Transport.(*http.Transport).DisableKeepAlives = true
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			return err
		}
		maps.Copy(req.Header, header)
		return finished(c.Do(req))
	}
}

func finished(res *http.Response, err error) error {
	if err != nil {
		return errors.Unwrap(err) // without the address, so that all are counted together
	}
	defer res.Body.Close()
	if _, err := io.Copy(io.Discard, res.Body); err != nil {
		return err
	} else if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated {
		return fmt.Errorf("status %d", res.StatusCode)
	}
	return nil
}

// gitAs returns the variables for Git with this way to sign in.
func gitAs(t *testing.T, authorization string) []string {
	return append(env.gitEnv(t, nil), "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: "+authorization)
}

// reason is the first thing that went wrong, without what differs each time, so that all of a kind are counted together.
func reason(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "rror") || strings.Contains(line, "fatal") || strings.Contains(line, "annot") || strings.Contains(line, "rejected") {
			return regexp.MustCompile(`[0-9a-f]{7,}|https?://\S+|\d+`).ReplaceAllString(strings.TrimSpace(line), "…")
		}
	}
	return strings.TrimSpace(out)
}

func gitIn(ctx context.Context, dir string, vars []string, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), vars...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %s: %s", args[0], reason(string(out)))
	}
	return nil
}

// How fast Giteon is when 50 people and 40 agents use it at the same time, and how much of the time is its own: whatever
// also goes without it is done directly at the forge in turns. The numbers are good for comparing two versions on one
// machine, and say little about another machine.
func TestLoad(t *testing.T) {
	const repositories, agentsEach, pullsEach = 10, 4, 8
	if out, err := env.docker(t, "run", "-d", "--rm", "--name", "giteon-load-look", "--network", "none", "-v", "/sys/fs/cgroup:/groups:ro",
		"--entrypoint", "sleep", postgresImage(t), "7200"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	env.dockerLater(t, "rm", "-f", "giteon-load-look")

	var (
		all      []worked
		browsers []*browser
		ids      []int64
		mu       sync.Mutex
	)
	megabytes := []int{1, 10, 1, 1, 10, 1, 1, 10, 1, 1}
	for i := range repositories {
		u := env.newUser(t, "load")
		full := u.name + "/work"
		env.api(t, u, "POST", "/user/repos", map[string]any{"name": "work", "private": true, "default_branch": "main"}, http.StatusCreated, nil)
		dir := filepath.Join(t.TempDir(), "work")
		corpus(t, u, dir, megabytes[i])
		env.mustGit(t, u, dir, "push", "-q", env.httpsRemote(full), "main")
		for n := range pullsEach {
			branch := fmt.Sprintf("asked/%d", n)
			env.mustGit(t, u, dir, "checkout", "-q", "-B", branch, "main")
			env.commit(t, u, dir, fmt.Sprintf("asked-%d.txt", n), strings.Repeat(randomHex(20)+"\n", 50))
		}
		env.mustGit(t, u, dir, "push", "-q", env.httpsRemote(full), "refs/heads/asked/*:refs/heads/asked/*")
		for n := range pullsEach {
			waitFor(t, "a pull request", func() bool { // the forge knows a branch a moment after the push
				status, _ := env.do(t, u, "POST", "/api/v1/repos/"+full+"/pulls", map[string]any{"title": fmt.Sprintf("Change %d", n), "head": fmt.Sprintf("asked/%d", n), "base": "main"})
				return status == http.StatusCreated
			})
		}
		var made struct{ ID int64 }
		env.api(t, u, "GET", "/repos/"+full, nil, http.StatusOK, &made)
		b := env.giteonBrowser(t, u)
		browsers, ids = append(browsers, b), append(ids, made.ID)
		b.ask(t, "", "PUT", fmt.Sprintf("/repos/%d/following", made.ID), nil, http.StatusOK, apitest.Following) // so that each push also has Giteon look
		for range agentsEach {
			all = append(all, env.newAgent(t, b, made.ID, full, u))
		}
	}
	// Four others write to each repository. Signing them in takes some minutes, because the edge limits that.
	const sessions = 50
	for n := len(browsers); n < sessions; n++ {
		u, a := env.newUser(t, "load"), all[n%repositories*agentsEach]
		env.api(t, a.owner, "PUT", "/repos/"+a.full+"/collaborators/"+u.name, map[string]any{"permission": "write"}, http.StatusNoContent, nil)
		browsers = append(browsers, env.giteonBrowser(t, u))
	}
	t.Log("| step | way | at once | done | failed | per second | median ms | 95 % ms | 99 % ms | longest ms | processor ms for one |")
	t.Log("|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---|")

	giteon := env.url(env.giteonHost)
	for _, many := range []int{1, 10, 40} {
		some := all[:many]
		t.Run(fmt.Sprintf("branches of a repository, %d agents", many), func(t *testing.T) {
			var through, direct []worker
			for _, a := range some {
				through = append(through, get(a.address+"/info/refs?service=git-upload-pack", nil, http.Header{"Authorization": {basic("agent", a.lease)}, "Git-Protocol": {"version=2"}}))
				direct = append(direct, get(env.httpsRemote(a.full)+"/info/refs?service=git-upload-pack", nil, http.Header{"Authorization": {a.owner.basicToken()}, "Git-Protocol": {"version=2"}}))
			}
			measure(t, way{name: "Giteon", workers: through}, way{name: "forge", workers: direct})
		})
	}
	for _, many := range []int{1, 10, 40} {
		some := all[:many]
		t.Run(fmt.Sprintf("clone, %d agents", many), func(t *testing.T) {
			clone := func(address, authorization string) worker {
				vars := gitAs(t, authorization)
				return func(ctx context.Context, _ int) error {
					dir, err := os.MkdirTemp("", "giteon-load-")
					if err != nil {
						return err
					}
					defer os.RemoveAll(dir)
					return gitIn(ctx, dir, vars, "clone", "-q", "--bare", address, "work")
				}
			}
			var through, direct []worker
			for _, a := range some {
				through = append(through, clone(a.address, basic("agent", a.lease)))
				direct = append(direct, clone(env.httpsRemote(a.full), a.owner.basicToken()))
			}
			measure(t, way{name: "Giteon", workers: through}, way{name: "forge", workers: direct})
		})
	}
	// Agents push small changes to a branch of their own.
	pushing := func(t *testing.T, address, branch, authorization string) worker {
		vars, dir := gitAs(t, authorization), filepath.Join(t.TempDir(), "work")
		if err := gitIn(t.Context(), "", vars, "clone", "-q", "--depth", "1", address, dir); err != nil {
			t.Fatal(err)
		}
		made := 0
		return func(ctx context.Context, _ int) error {
			made++
			if err := os.WriteFile(filepath.Join(dir, "change.txt"), []byte(fmt.Sprintf("%d %s\n", made, randomHex(200))), 0o600); err != nil {
				return err
			} else if err := gitIn(ctx, dir, vars, "add", "change.txt"); err != nil {
				return err
			} else if err := gitIn(ctx, dir, vars, "commit", "-q", "-m", "change"); err != nil {
				return err
			}
			return gitIn(ctx, dir, vars, "push", "-q", "origin", "HEAD:refs/heads/"+branch)
		}
	}
	for _, many := range []int{1, 10, 40} {
		some := all[:many]
		t.Run(fmt.Sprintf("commit and push, %d agents", many), func(t *testing.T) {
			var through, direct []worker
			for _, a := range some {
				branch := fmt.Sprintf("agents/%s/push-%d", a.name, many)
				through = append(through, pushing(t, a.address, branch, basic("agent", a.lease)))
				direct = append(direct, pushing(t, env.httpsRemote(a.full), "direct/"+branch, a.owner.basicToken()))
			}
			measure(t, way{name: "Giteon", workers: through}, way{name: "forge", workers: direct})
		})
	}

	// Somebody starts all their agents in the same moment. Each does one small task.
	t.Run("50 agents of one person at the same moment", func(t *testing.T) {
		u, b := all[0].owner, browsers[0]
		crew := slices.Clone(all[:agentsEach])
		for len(crew) < 50 {
			crew = append(crew, env.newAgent(t, b, ids[0], all[0].full, u))
		}
		var tasks []worker
		for _, a := range crew {
			body, _ := json.Marshal(map[string]any{"repository": fmt.Sprint(a.repository)})
			tasks = append(tasks, func(ctx context.Context, n int) error {
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, env.url(env.giteonHost)+"/api/v1/leases", bytes.NewReader(body))
				if err != nil {
					return err
				}
				req.Header.Set("Authorization", "Bearer "+a.key)
				if err := finished(env.client().Do(req)); err != nil {
					return fmt.Errorf("lease: %w", err)
				}
				vars := gitAs(t, basic("agent", a.lease))
				dir, err := os.MkdirTemp("", "giteon-load-")
				if err != nil {
					return err
				}
				defer os.RemoveAll(dir)
				if err := gitIn(ctx, dir, vars, "clone", "-q", a.address, "."); err != nil {
					return err
				} else if err := os.WriteFile(filepath.Join(dir, "change.txt"), []byte(randomHex(500)), 0o600); err != nil {
					return err
				} else if err := gitIn(ctx, dir, vars, "add", "change.txt"); err != nil {
					return err
				} else if err := gitIn(ctx, dir, vars, "commit", "-q", "-m", "change"); err != nil {
					return err
				}
				return gitIn(ctx, dir, vars, "push", "-q", "origin", "HEAD:refs/heads/agents/"+a.name+"/"+filepath.Base(dir))
			})
		}
		measure(t, way{name: "a lease, a clone, a commit and a push", workers: tasks, each: 1})
	})

	session := func(n int) *http.Client { // each has a connection of its own, as browsers do
		c := env.client()
		c.Jar = browsers[n].Jar
		return c
	}
	asks := func(path func(n int) string) (list []worker) {
		for n := range sessions {
			list = append(list, get(giteon+path(n), session(n), nil))
		}
		return list
	}
	t.Run("API, 50 at once", func(t *testing.T) {
		var agent, lease []worker
		for n := range sessions {
			a := all[n%len(all)]
			agent = append(agent, get(giteon+"/api/v1/agent", env.client(), http.Header{"Authorization": {"Bearer " + a.key}}))
		}
		c := env.client()
		for _, a := range all {
			body, _ := json.Marshal(map[string]any{"repository": fmt.Sprint(a.repository)})
			lease = append(lease, func(ctx context.Context, _ int) error {
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, giteon+"/api/v1/leases", bytes.NewReader(body))
				if err != nil {
					return err
				}
				req.Header.Set("Authorization", "Bearer "+a.key)
				return finished(c.Do(req))
			})
		}
		measure(t,
			way{name: "an agent asks who it is", workers: agent, each: 50},    // some have two workers, and an agent may call 600 times in a minute
			way{name: "a lease", workers: lease, each: 90 / (loadRounds + 1)}, // an agent has at most 100
			way{name: "a repository", workers: asks(func(n int) string { return fmt.Sprintf("/api/v1/repos/%d", ids[n%repositories]) })},
			way{name: "the repositories", workers: asks(func(int) string { return "/api/v1/repos" })})
	})
	look := func(pause time.Duration) func(t *testing.T) {
		return func(t *testing.T) {
			measure(t,
				way{name: "the first page", pause: pause, workers: asks(func(int) string { return "/" })},
				way{name: "a repository's page", pause: pause, workers: asks(func(n int) string { return fmt.Sprintf("/repositories/%d", ids[n%repositories]) })},
				way{name: "the agents", pause: pause, workers: asks(func(int) string { return "/agents" })})
		}
	}
	t.Run("pages, 50 at once", look(0))
	t.Run("pages, 50 people who open one every two seconds", look(2*time.Second))

	t.Run("what one page asks the forge, 10 at once", func(t *testing.T) {
		var ways []way
		for _, path := range []string{"/user", "/repositories/%d", "/repos/%s/assignees", "/repos/%s/commits?sha=refs/heads/main&stat=false&files=false&verification=false&limit=40",
			"/repos/%s/branches?limit=50", "/repos/%s/pulls?state=open&sort=recentupdate&limit=10", "/repos/%s/issues?type=pulls&state=open&sort=recentupdate&limit=10", "/repos/%s/pulls/1"} {
			var some []worker
			for i := range repositories {
				address, u := path, all[i*agentsEach]
				if strings.Contains(path, "%d") {
					address = fmt.Sprintf(path, ids[i])
				} else if strings.Contains(path, "%s") {
					address = fmt.Sprintf(path, u.full)
				}
				some = append(some, get(env.url(env.gitHost)+"/api/v1"+address, env.client(), http.Header{"Authorization": {"token " + u.owner.token}}))
			}
			name, _, _ := strings.Cut(path, "?")
			ways = append(ways, way{name: name, workers: some})
		}
		measure(t, ways...)
	})

	// The same people, while the agents don't rest at all.
	t.Run("the same while 40 agents clone, commit and push", func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		var (
			busy   sync.WaitGroup
			rounds atomic.Int64
			errs   = map[string]int{}
		)
		for _, a := range all {
			vars := gitAs(t, basic("agent", a.lease))
			busy.Go(func() {
				for ctx.Err() == nil {
					err := func() error {
						dir, err := os.MkdirTemp("", "giteon-load-")
						if err != nil {
							return err
						}
						defer os.RemoveAll(dir)
						if err := gitIn(ctx, dir, vars, "clone", "-q", a.address, "."); err != nil {
							return err
						}
						for range 3 {
							if err := os.WriteFile(filepath.Join(dir, "change.txt"), []byte(randomHex(500)), 0o600); err != nil {
								return err
							} else if err := gitIn(ctx, dir, vars, "add", "change.txt"); err != nil {
								return err
							} else if err := gitIn(ctx, dir, vars, "commit", "-q", "-m", "change"); err != nil {
								return err
							} else if err := gitIn(ctx, dir, vars, "push", "-q", "origin", "HEAD:refs/heads/agents/"+a.name+"/"+filepath.Base(dir)); err != nil {
								return err
							}
						}
						return nil
					}()
					if err == nil && ctx.Err() == nil {
						rounds.Add(1)
					} else if ctx.Err() == nil {
						mu.Lock()
						errs[err.Error()]++
						mu.Unlock()
					}
				}
			})
		}
		begin := time.Now()
		look(2 * time.Second)(t)
		took := time.Since(begin)
		stop()
		busy.Wait()
		t.Logf("meanwhile the agents did %d rounds of one clone and three pushes in %.0f s, %.1f a second", rounds.Load(), took.Seconds(), float64(rounds.Load())/took.Seconds())
		for why, n := range errs {
			t.Errorf("agents: %d times: %s", n, why)
		}
	})
	t.Run("pages, 50 at once, with the agents' branches", look(0))
}

// Agents leave many small commits and branches behind. Git tidies up a repository now and then, and until then all of its
// work gets slower.
func TestLoadOfOldRepository(t *testing.T) {
	const workers = 10
	u := env.newUser(t, "load")
	full, dir := u.name+"/work", filepath.Join(t.TempDir(), "work")
	env.api(t, u, "POST", "/user/repos", map[string]any{"name": "work", "private": true, "default_branch": "main"}, http.StatusCreated, nil)
	corpus(t, u, dir, 10)
	env.mustGit(t, u, dir, "push", "-q", env.httpsRemote(full), "main")
	var made struct{ ID int64 }
	env.api(t, u, "GET", "/repos/"+full, nil, http.StatusOK, &made)
	b, vars := env.giteonBrowser(t, u), gitAs(t, u.basicToken())
	var clones []string
	for i := range workers {
		clones = append(clones, filepath.Join(t.TempDir(), fmt.Sprint(i)))
		env.mustGit(t, u, "", "clone", "-q", "--depth", "1", env.httpsRemote(full), clones[i])
	}
	ms := func(do func(n int)) int64 {
		do(0)
		begin := time.Now()
		for n := range 5 {
			do(n + 1)
		}
		return time.Since(begin).Milliseconds() / 5
	}
	t.Log("| pushes to new branches | per second | a clone, ms | the repository's page, ms |")
	t.Log("|---:|---:|---:|---:|")
	done, speed := 0, 0.0
	for _, pushes := range []int{0, 250, 1000, 2000} {
		if n := (pushes - done) / workers; n > 0 {
			begin := time.Now()
			var all sync.WaitGroup
			for i, clone := range clones {
				all.Go(func() {
					for k := range n {
						env.commit(t, u, clone, "change.txt", randomHex(10))
						if err := gitIn(t.Context(), clone, vars, "push", "-q", "origin", fmt.Sprintf("HEAD:refs/heads/work/%d/%d/%d", pushes, i, k)); err != nil {
							t.Error(err)
						}
					}
				})
			}
			all.Wait()
			speed = float64(pushes-done) / time.Since(begin).Seconds()
			done = pushes
		}
		to := t.TempDir()
		clone := ms(func(n int) {
			env.mustGit(t, u, "", "clone", "-q", "--bare", env.httpsRemote(full), filepath.Join(to, fmt.Sprint(n)))
		})
		page := ms(func(int) { b.giteon(t, fmt.Sprintf("/repositories/%d", made.ID), http.StatusOK) })
		t.Logf("| %d | %.1f | %d | %d |", pushes, speed, clone, page)
	}
}

// postgresImage is an image that is there anyway and has a shell.
func postgresImage(t *testing.T) string {
	t.Helper()
	out, err := env.docker(t, "inspect", "-f", "{{.Config.Image}}", env.container("postgres"))
	return strings.TrimSpace(must(t, out, err))
}
