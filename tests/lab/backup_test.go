//go:build lab

package lab

import (
	"archive/tar"
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// GIT-013: a backup restores to an identical instance, and a damaged or foreign one is refused.
func TestBackupAndRestore(t *testing.T) {
	alice, bob := env.newUser(t, "alice"), env.newUser(t, "bob")
	repo, dir := env.newRepo(t, alice, "vault")
	const title = "remember-this-issue-title"
	env.mustGit(t, alice, dir, "lfs", "install", "--local")
	env.mustGit(t, alice, dir, "lfs", "track", "*.bin")
	env.mustGit(t, alice, dir, "add", ".gitattributes")
	env.commit(t, alice, dir, "asset.bin", strings.Repeat("large file ", 1<<16))
	env.mustGit(t, alice, dir, "tag", "v1")
	env.mustGit(t, alice, dir, "push", "-q", "origin", "main", "v1", "HEAD:refs/heads/topic")
	env.api(t, alice, "POST", "/repos/"+repo+"/issues", map[string]any{"title": title}, http.StatusCreated, nil)
	head := strings.TrimSpace(env.mustGit(t, alice, dir, "rev-parse", "HEAD"))

	// Three things a forge can hold that must not stop a restore: commits with a malformed time zone, as
	// old imported history has, a file that is missing on the server, and an interrupted LFS upload.
	damaged, damagedDir := env.newRepo(t, alice, "damaged")
	tree := strings.TrimSpace(env.mustGit(t, alice, damagedDir, "rev-parse", "HEAD^{tree}"))
	const who, malformed = "Old Import <old@example.invalid> 1200000000 +051800", 6
	for i := range malformed {
		file := filepath.Join(t.TempDir(), "commit")
		if err := os.WriteFile(file, []byte("tree "+tree+"\nauthor "+who+"\ncommitter "+who+"\n\nimported "+itoa(i)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		id := strings.TrimSpace(env.mustGit(t, alice, damagedDir, "hash-object", "-t", "commit", "-w", "--literally", file))
		env.mustGit(t, alice, damagedDir, "push", "-q", "origin", id+":refs/heads/imported-"+itoa(i))
	}
	lost := strings.TrimSpace(env.mustGit(t, alice, damagedDir, "rev-parse", "HEAD:README.md"))
	gone, err := env.docker(t, "exec", env.container("forgejo"), "rm", "/var/lib/gitea/git/repositories/"+damaged+".git/objects/"+lost[:2]+"/"+lost[2:])
	must(t, gone, err)
	partial := "/var/lib/gitea/git/lfs/tmp/upload-" + randomHex(4)
	left, err := env.docker(t, "exec", env.container("forgejo"), "sh", "-c", "echo partial > "+partial)
	must(t, left, err)
	env.dockerLater(t, "exec", env.container("forgejo"), "rm", "-f", partial)

	// Under .lab, because the lab VM can mount files only from this repository.
	state := filepath.Join(filepath.Dir(filepath.Dir(env.caFile)), "test-"+randomHex(4))
	t.Cleanup(func() { _ = os.RemoveAll(state) })
	// These backups are deleted again, so the lab's monitoring must not count them.
	script := func(extraEnv []string, name string, args ...string) (string, error) {
		return run(t, env.root, append([]string{"GITEON_METRICS_DIR=" + filepath.Join(state, "metrics")}, extraEnv...), filepath.Join(env.root, "infra/scripts", name), args...)
	}
	backups := "GITEON_BACKUP_DIR=" + filepath.Join(state, "backups")
	out, err := script(nil, "backup.sh", "keys")
	must(t, out, err)
	out, err = script([]string{backups}, "backup.sh")
	must(t, out, err)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	backup := lines[len(lines)-1]
	t.Log(strings.Join(lines, "\n"))

	// Written after the backup, so it must not be in the restored copy.
	env.api(t, alice, "POST", "/repos/"+repo+"/issues", map[string]any{"title": "too late"}, http.StatusCreated, nil)

	// Everything below uses the copy that has been in the other storage and back.
	storage := offsite(t, filepath.Join(state, "storage"))
	out, err = script([]string{backups, storage}, "offsite.sh", "push")
	must(t, out, err)
	out, err = script([]string{storage}, "offsite.sh", "fetch", filepath.Base(backup), filepath.Join(state, "fetched"))
	must(t, out, err)
	backup = filepath.Join(state, "fetched", filepath.Base(backup))

	t.Run("nothing readable is stored", func(t *testing.T) {
		entries, err := os.ReadDir(backup)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			b, err := os.ReadFile(filepath.Join(backup, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			if encrypted := strings.HasPrefix(string(b), "age-encryption.org/v1"); encrypted != strings.HasSuffix(e.Name(), ".age") {
				t.Errorf("%s: encrypted = %v", e.Name(), encrypted)
			}
			for _, private := range []string{title, alice.name, "vault"} {
				if strings.Contains(string(b), private) {
					t.Errorf("%s contains %q", e.Name(), private)
				}
			}
		}
	})

	restoreEnv := func(project string, more ...string) []string {
		return append([]string{"GITEON_RESTORE_PROJECT=" + project, "GITEON_RESTORE_STATE_DIR=" + filepath.Join(state, project)}, more...)
	}
	t.Run("damaged and foreign backups are refused", func(t *testing.T) {
		damage := func(file string, change func([]byte) []byte) string {
			copyDir := filepath.Join(t.TempDir(), "copy")
			if err := os.CopyFS(copyDir, os.DirFS(backup)); err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(copyDir, file)
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, change(b), 0o600); err != nil {
				t.Fatal(err)
			}
			return copyDir
		}
		flip := func(b []byte) []byte { b[len(b)/2] ^= 1; return b }
		strangers := filepath.Join(state, "other-keys")
		out, err := script([]string{"GITEON_BACKUP_KEYS_DIR=" + strangers}, "backup.sh", "keys")
		must(t, out, err)

		for name, tc := range map[string]struct {
			dir  string
			env  []string
			want string
		}{
			"one flipped bit in the data": {damage("forgejo-data.tar.age", flip), nil, "does not match the manifest"},
			"an edited manifest":          {damage("manifest.json", func(b []byte) []byte { return append(b, ' ') }), nil, "signature is not valid"},
			"signed by someone else":      {backup, []string{"GITEON_BACKUP_KEYS_DIR=" + strangers}, "signature is not valid"},
			"the wrong decryption key":    {backup, []string{"GITEON_BACKUP_IDENTITY=" + filepath.Join(strangers, "age-identity.txt")}, "no identity matched"},
			"an existing instance":        {backup, []string{"GITEON_RESTORE_PROJECT=" + env.project}, "already exists"},
		} {
			out, err := script(append(restoreEnv("giteon-restore-refused"), tc.env...), "restore.sh", tc.dir)
			if err == nil || !strings.Contains(out, tc.want) {
				t.Errorf("%s: err = %v, output %q; want %q", name, err, out, tc.want)
			}
			_ = os.RemoveAll(filepath.Join(state, "giteon-restore-refused"))
		}
		if out, _ := env.docker(t, "volume", "ls", "-q", "--filter", "name=giteon-restore-refused"); strings.TrimSpace(out) != "" {
			t.Errorf("a refused restore left volumes behind: %s", out)
		}
	})

	t.Run("the restored copy is complete, usable and isolated", func(t *testing.T) {
		const project = "giteon-restore-drill"
		t.Cleanup(func() {
			out, err := script([]string{"GITEON_PROJECT=" + project, "GITEON_EDGE=off", "EDGE_SUBNET=172.30.11.0/24", "EDGE_DYNAMIC_RANGE=172.30.11.128/25", "EDGE_PROXY_IP=172.30.11.2"}, "lab.sh", "destroy", "--yes")
			if err != nil {
				t.Logf("could not remove %s: %s", project, out)
			}
		})
		out, err := script(restoreEnv(project), "restore.sh", backup)
		must(t, out, err)
		report := out[strings.Index(out, "{"):]
		var result struct {
			Result   string
			Compared struct {
				Tables, Refs, Files int
				LFSObjects          int `json:"lfs_objects"`
			}
			Warnings []string
		}
		if err := json.Unmarshal([]byte(report), &result); err != nil {
			t.Fatal(err)
		}
		t.Log(report)
		if c := result.Compared; c.Tables < 50 || c.Refs < 5 || c.LFSObjects < 1 || c.Files < 10 {
			t.Errorf("suspiciously little was compared: %+v", c)
		}
		// Problems of the original are all reported, and many harmless ones can't hide a serious one.
		warnings := strings.Join(result.Warnings, "\n")
		for _, want := range []string{damaged + ".git: missing blob " + lost, damaged + ".git: " + itoa(malformed) + " malformed objects"} {
			if !strings.Contains(warnings, want) {
				t.Errorf("the warnings lack %q:\n%s", want, warnings)
			}
		}
		if strings.Contains(warnings, repo) {
			t.Errorf("a sound repository is reported:\n%s", warnings)
		}

		// Giteon tells from this that it runs on a restored database, and refuses cursors from before (ADR 0007).
		identity := func(container string) string {
			out, err := env.docker(t, "exec", "-u", "postgres", container, "psql", "-qAtc", "SELECT system_identifier FROM pg_control_system()")
			return strings.TrimSpace(must(t, out, err))
		}
		if original, copied := identity(env.container("postgres")), identity(project+"-postgres-1"); original == copied || copied == "" {
			t.Errorf("the original database is %q and the restored one %q", original, copied)
		}

		// There are no published ports, so ask from inside. The token goes in through the environment.
		inside := func(u *user, script string) (string, error) {
			return env.docker(t, "exec", "-e", "AUTH=Authorization: "+u.basicToken(), "-e", "GIT_CONFIG_GLOBAL=/dev/null",
				project+"-forgejo-1", "sh", "-euc", script)
		}
		const base = "http://127.0.0.1:3000/"
		issues, err := inside(alice, `wget -qO- --header "$AUTH" `+base+`api/v1/repos/`+repo+`/issues`)
		must(t, issues, err)
		if !strings.Contains(issues, title) || strings.Contains(issues, "too late") {
			t.Errorf("restored issues are not from the moment of the backup: %s", issues)
		}
		clone, err := inside(alice, `d=$(mktemp -d); git -c http.extraHeader="$AUTH" clone -q --mirror `+base+repo+`.git $d && git -C $d for-each-ref --format="%(refname) %(objectname)"`)
		must(t, clone, err)
		for _, ref := range []string{"refs/heads/main " + head, "refs/heads/topic " + head, "refs/tags/v1 " + head} {
			if !strings.Contains(clone, ref) {
				t.Errorf("the clone lacks %s:\n%s", ref, clone)
			}
		}
		if out, err := inside(bob, `wget -qO- --header "$AUTH" `+base+`api/v1/repos/`+repo); err == nil || !strings.Contains(out, "404 Not Found") {
			t.Errorf("an outsider reading the repository after the restore: err = %v, want a 404: %s", err, out)
		}
		hostKey := func(p string) string {
			out, err := env.docker(t, "exec", p+"-forgejo-1", "sha256sum", "/var/lib/gitea/ssh/gitea.rsa")
			return must(t, out, err)
		}
		if hostKey(project) != hostKey(env.project) {
			t.Error("the SSH host key changed, so every client would see a warning")
		}

		if ports, err := env.docker(t, "port", project+"-forgejo-1"); err != nil || strings.TrimSpace(ports) != "" {
			t.Errorf("the restored copy publishes ports: %s %v", ports, err)
		}
		if !hasDefaultRoute(t, env.project) {
			t.Fatal("control: the original has no route out either, so this proves nothing")
		}
		if hasDefaultRoute(t, project) {
			t.Error("the restored copy has a route out")
		}
	})

	// The signature and the checksums are right here, so only the comparison with the original can tell.
	t.Run("a signed backup that differs from the original is refused", func(t *testing.T) {
		const project = "giteon-restore-differs"
		for name, change := range map[string]func(string, []byte) ([]byte, bool){
			"one flipped bit in a Git object": func(file string, b []byte) ([]byte, bool) {
				if strings.Contains(file, repo+".git/objects/") && len(b) > 0 {
					b[len(b)/2] ^= 1
					return b, true
				}
				return b, false
			},
			"a missing file": func(file string, b []byte) ([]byte, bool) { return nil, file == "./ssh/gitea.rsa.pub" },
		} {
			// New folders each time: the lab VM can take a second to notice that a deleted path is back.
			dir := filepath.Join(state, "differs-"+randomHex(2))
			resign(t, backup, dir, filepath.Join(filepath.Dir(filepath.Dir(env.caFile)), "backup-keys"), change)
			restored := "GITEON_RESTORE_STATE_DIR=" + dir + "-restored"
			out, err := script(restoreEnv(project, restored), "restore.sh", dir)
			if err == nil || !strings.Contains(out, "the restored data differs from the original") {
				t.Errorf("%s: err = %v: %s", name, err, out)
			}
			out, err = script([]string{"GITEON_PROJECT=" + project, "GITEON_STATE_DIR=" + dir + "-restored", "GITEON_EDGE=off", "EDGE_SUBNET=172.30.11.0/24", "EDGE_DYNAMIC_RANGE=172.30.11.128/25", "EDGE_PROXY_IP=172.30.11.2"}, "lab.sh", "destroy", "--yes")
			must(t, out, err)
		}
	})
}

func hasDefaultRoute(t *testing.T, project string) bool {
	t.Helper()
	out, err := env.docker(t, "exec", project+"-forgejo-1", "cat", "/proc/net/route")
	lines := strings.Split(strings.TrimSpace(must(t, out, err)), "\n")
	if len(lines) < 2 {
		t.Fatalf("no routes at all in %s: %s", project, out)
	}
	for _, line := range lines[1:] {
		if f := strings.Fields(line); len(f) > 1 && f[1] == "00000000" {
			return true
		}
	}
	return false
}

// resign copies a backup, changes the first file in its data archive that change accepts (nil drops the
// file), and signs the result with the real keys.
func resign(t *testing.T, backup, dir, keys string, change func(name string, b []byte) ([]byte, bool)) {
	t.Helper()
	if err := os.CopyFS(dir, os.DirFS(backup)); err != nil {
		t.Fatal(err)
	}
	const archive = "forgejo-data.tar.age"
	plain, err := exec.Command("age", "--decrypt", "--identity", filepath.Join(keys, "age-identity.txt"), filepath.Join(backup, archive)).Output()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	w, done := tar.NewWriter(&out), false
	for r := tar.NewReader(bytes.NewReader(plain)); ; {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		if !done && h.Typeflag == tar.TypeReg {
			var changed []byte
			if changed, done = change(h.Name, b); done {
				if changed == nil {
					continue
				}
				b = changed
			}
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil || !done {
		t.Fatalf("nothing was changed (%v)", err)
	}
	seal := exec.Command("age", "--encrypt", "--recipients-file", filepath.Join(keys, "recipients.txt"))
	seal.Stdin = &out
	sealed, err := seal.Output()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(backup, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(b, &manifest); err != nil {
		t.Fatal(err)
	}
	for _, f := range manifest["files"].([]any) {
		if f := f.(map[string]any); f["name"] == archive {
			sum := sha256.Sum256(sealed)
			f["sha256"], f["bytes"] = hex.EncodeToString(sum[:]), len(sealed)
		}
	}
	if b, err = json.Marshal(manifest); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{archive: sealed, "manifest.json": b} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(dir, "manifest.json.sig")); err != nil {
		t.Fatal(err)
	}
	msg, err := run(t, "", nil, "ssh-keygen", "-q", "-Y", "sign", "-n", "giteon-backup", "-f", filepath.Join(keys, "signing_key"), filepath.Join(dir, "manifest.json"))
	must(t, msg, err)
}

// GIT-013: however a backup is cut short, the script starts the service again, removes its lock and reports
// the failure.
func TestInterruptedBackup(t *testing.T) {
	script := filepath.Join(env.root, "infra/scripts/backup.sh")
	for name, interrupt := range map[string]func(t *testing.T, vars []string){
		// The script can't write its messages any more. head leaves after the first line.
		"the terminal is gone": func(t *testing.T, vars []string) {
			out, err := run(t, env.root, vars, "bash", "-c", `"$0" 2>&1 | head -n 1; exit "${PIPESTATUS[0]}"`, script)
			if err == nil || strings.TrimSpace(out) != "stopping writers" {
				t.Fatalf("err = %v: %s", err, out)
			}
		},
		// As a terminal does it: every process gets the signal, Compose included.
		"Ctrl-C while the service stops": func(t *testing.T, vars []string) { ctrlC(t, vars, script, "stopping writers") },
		"Ctrl-C again while the service starts again": func(t *testing.T, vars []string) {
			ctrlC(t, vars, script, "copying databases", "starting the service again")
		},
	} {
		t.Run(name, func(t *testing.T) {
			state := filepath.Join(filepath.Dir(filepath.Dir(env.caFile)), "test-"+randomHex(4))
			t.Cleanup(func() { _ = os.RemoveAll(state) })
			vars := []string{"GITEON_BACKUP_DIR=" + state, "GITEON_METRICS_DIR=" + state}
			out, err := run(t, env.root, vars, script, "keys")
			must(t, out, err)
			interrupt(t, vars)

			time.Sleep(3 * time.Second) // a container that is still stopping answers for a moment
			var down []string
			for _, url := range []string{env.url(env.gitHost) + "/api/healthz", env.url(env.giteonHost) + "/readyz"} {
				res, err := env.client().Get(url)
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				if res.StatusCode != http.StatusOK {
					down = append(down, url+" = "+res.Status)
				}
			}
			if len(down) != 0 {
				t.Errorf("after the script has ended: %v", down)
				out, err := run(t, env.root, nil, filepath.Join(env.root, "infra/scripts/lab.sh"), "up")
				must(t, out, err)
			}
			report, err := os.ReadFile(filepath.Join(state, "backup-"+env.project+"-last-run.prom"))
			if err != nil || !strings.Contains(string(report), `giteon_backup_last_run_success{project="`+env.project+`"} 0`) {
				t.Errorf("the failed run is reported as %q (%v)", report, err)
			}
			if left, _ := filepath.Glob(filepath.Join(filepath.Dir(state), "*.backup-lock")); len(left) != 0 {
				t.Errorf("the lock is still there: %v", left)
			}
		})
	}
}

// ctrlC runs a script and sends an interrupt to it and all its children shortly after each of the given lines.
func ctrlC(t *testing.T, vars []string, script string, lines ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), script)
	cmd.Dir, cmd.Env = env.root, append(os.Environ(), vars...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderr, err := cmd.StderrPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for s := bufio.NewScanner(stderr); s.Scan(); {
		out.WriteString(s.Text() + "\n")
		if len(lines) > 0 && strings.HasPrefix(s.Text(), lines[0]) {
			lines = lines[1:]
			time.Sleep(700 * time.Millisecond) // the step that the line announces is under way
			if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := cmd.Wait(); err == nil || len(lines) != 0 {
		t.Fatalf("err = %v, not reached: %v: %s", err, lines, out.String())
	}
	t.Log(out.String())
}

// GIT-013: a backup taken while something could write is never signed.
func TestBackupNeedsStoppedWriters(t *testing.T) {
	state := filepath.Join(filepath.Dir(filepath.Dir(env.caFile)), "test-"+randomHex(4))
	t.Cleanup(func() { _ = os.RemoveAll(state) })
	backups := filepath.Join(state, "backups")
	backup := func(args ...string) (string, error) {
		return run(t, env.root, []string{"GITEON_BACKUP_DIR=" + backups, "GITEON_METRICS_DIR=" + state}, filepath.Join(env.root, "infra/scripts/backup.sh"), args...)
	}
	out, err := backup("keys")
	must(t, out, err)

	type result struct {
		out string
		err error
	}
	first := make(chan result, 1)
	go func() {
		out, err := backup()
		first <- result{out, err}
	}()
	waitFor(t, "the backup to stop Forgejo", func() bool {
		out, _ := env.docker(t, "inspect", "--format", "{{.State.Running}}", env.container("forgejo"))
		return strings.TrimSpace(out) == "false"
	})
	if out, err := backup(); err == nil || !strings.Contains(out, "another backup") {
		t.Errorf("a second backup at the same time: err = %v: %s", err, out)
	}
	waitFor(t, "the copy to begin", func() bool {
		found, _ := filepath.Glob(filepath.Join(backups, "*.partial", "inventory.txt.age"))
		return len(found) == 1
	})
	// What "lab.sh up" would do. Not Forgejo, because tar sometimes sees its files change before the script checks.
	out, err = env.docker(t, "start", env.container("giteond"))
	must(t, out, err)
	if r := <-first; r.err == nil || !strings.Contains(r.out, "was started during the copy") {
		t.Errorf("giteond started during the copy, and the backup ended with err = %v: %s", r.err, r.out)
	}
	entries, err := os.ReadDir(backups)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".partial") {
			t.Errorf("%s looks like a complete backup", e.Name())
		}
	}
	if len(entries) != 1 {
		t.Errorf("found %d folders, want only the incomplete one", len(entries))
	}
	// What the alerts read: a failed run, and no backup.
	report, err := os.ReadFile(filepath.Join(state, "backup-"+env.project+"-last-run.prom"))
	if err != nil || !strings.Contains(string(report), `giteon_backup_last_run_success{project="`+env.project+`"} 0`) {
		t.Errorf("the failed run is reported as %q (%v)", report, err)
	}
	if _, err := os.Stat(filepath.Join(state, "backup-"+env.project+"-last-success.prom")); !os.IsNotExist(err) {
		t.Errorf("a failed run reported a backup (%v)", err)
	}
	waitFor(t, "Forgejo to come back", func() bool {
		status, _ := env.do(t, nil, "GET", "/api/healthz", nil)
		return status == http.StatusOK
	})
}

// offsite makes a folder stand in for the storage off the host, and returns the setting for it. That the real
// storage refuses to change or delete anything has to be tested there.
func offsite(t *testing.T, dir string) string {
	t.Helper()
	config := filepath.Join(t.TempDir(), "rclone.conf")
	write(t, config, "[offsite]\ntype = alias\nremote = "+dir+"\n")
	return "GITEON_OFFSITE_CONFIG=" + config
}

// s3 makes a folder stand in for the storage as well, but over the protocol that the real one speaks. It
// answers differently in places, for example for a folder that doesn't exist.
func s3(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "backups"), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	_ = l.Close()
	cmd := exec.Command("rclone", "serve", "s3", "--config", "/dev/null", "--addr", address, "--auth-key", "test,test-secret", dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	waitFor(t, "the storage", func() bool {
		c, err := net.Dial("tcp", address)
		if err == nil {
			_ = c.Close()
		}
		return err == nil
	})
	config := filepath.Join(t.TempDir(), "rclone.conf")
	write(t, config, "[bucket]\ntype = s3\nprovider = Other\naccess_key_id = test\nsecret_access_key = test-secret\nendpoint = http://"+address+
		"\nno_check_bucket = true\nno_head = true\n\n[offsite]\ntype = alias\nremote = bucket:backups\n")
	return "GITEON_OFFSITE_CONFIG=" + config
}

// GIT-013: only finished and sound backups are copied, none is replaced, and success is reported only if the copy
// is complete.
func TestOffsiteCopy(t *testing.T) {
	dir := t.TempDir()
	backups, storage, metrics := filepath.Join(dir, "backups"), filepath.Join(dir, "storage"), filepath.Join(dir, "metrics")
	config := s3(t, storage)
	storage = filepath.Join(storage, "backups")
	script := func(args ...string) (string, error) {
		return run(t, env.root, []string{"GITEON_BACKUP_DIR=" + backups, "GITEON_METRICS_DIR=" + metrics, config}, filepath.Join(env.root, "infra/scripts/offsite.sh"), args...)
	}
	fails := func(want string, args ...string) {
		t.Helper()
		if out, err := script(args...); err == nil || !strings.Contains(out, want) {
			t.Errorf("%v: err = %v, output %q; want %q", args, err, out, want)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	generation := func(days int, suffix string) (string, string) {
		asOf := now.AddDate(0, 0, -days)
		name := asOf.Format("20060102T150405Z") + "-" + suffix
		if err := os.MkdirAll(filepath.Join(backups, name), 0o700); err != nil {
			t.Fatal(err)
		}
		data := "data of " + name
		sum := sha256.Sum256([]byte(data))
		write(t, filepath.Join(backups, name, "data.age"), data)
		write(t, filepath.Join(backups, name, "manifest.json"), `{"data_as_of": "`+asOf.Format(time.RFC3339)+`", "files": [{"name": "data.age", "sha256": "`+hex.EncodeToString(sum[:])+`"}]}`)
		return name, strconv.FormatInt(asOf.Unix(), 10)
	}
	reported := func(want string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(metrics, "backup-"+env.project+"-last-copy.prom"))
		if line := `giteon_backup_copied_data_as_of_timestamp_seconds{project="` + env.project + `"} ` + want + "\n"; err != nil || string(b) != line {
			t.Errorf("reported %q (%v), want %q", b, err, line)
		}
	}
	stored := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(storage, name, "data.age"))
		return string(b)
	}

	// The alert needs a value even if nothing has ever worked.
	good := config
	config = "GITEON_OFFSITE_CONFIG=" + filepath.Join(dir, "missing.conf")
	fails("missing.conf is missing", "push")
	reported("0")
	config = good

	unfinished, _ := generation(0, "ffffff.partial")
	fails("there is no backup", "push")

	expired, _ := generation(60, "cccccc")
	missed, _ := generation(3, "aaaaaa")
	newest, newestTime := generation(2, "bbbbbb")
	for range 2 { // the second time there is nothing left to do
		out, err := script("push")
		must(t, out, err)
	}
	reported(newestTime)
	for name, want := range map[string]string{newest: "data of " + newest, missed: "data of " + missed, expired: "", unfinished: ""} {
		if got := stored(name); got != want {
			t.Errorf("%s: the storage has %q, want %q", name, got, want)
		}
	}

	// A file that was changed on this host does not replace the good copy, and does not hold up a new backup.
	next, nextTime := generation(1, "dddddd")
	write(t, filepath.Join(backups, missed, "data.age"), "changed afterwards")
	fails("immutable file modified", "push")
	if got := stored(missed); got != "data of "+missed {
		t.Errorf("the good copy was replaced with %q", got)
	}
	reported(nextTime)

	out, err := script("list")
	must(t, out, err)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 || !strings.HasSuffix(lines[1], "  "+missed) || !strings.HasSuffix(lines[3], "  "+next) {
		t.Errorf("the list is\n%s", out)
	}
	out, err = script("fetch", missed, filepath.Join(dir, "fetched"))
	must(t, out, err)
	if b, err := os.ReadFile(filepath.Join(dir, "fetched", missed, "data.age")); err != nil || string(b) != "data of "+missed {
		t.Errorf("fetched %q (%v), want the original", b, err)
	}
	fails("there is no 2026", "fetch", "20260101T000000Z-eeeeee", filepath.Join(dir, "fetched"))

	// A new backup that is already damaged here.
	broken, _ := generation(0, "eeeeee")
	write(t, filepath.Join(backups, broken, "data.age"), "damaged")
	fails(broken+" does not match its manifest", "push")
	if got := stored(broken); got != "" {
		t.Errorf("a damaged backup was copied: %q", got)
	}
	reported(nextTime)

	// A copy that looks right by size and time, but isn't.
	broken, _ = generation(0, "eeeeee")
	config = offsite(t, storage)
	if err := os.CopyFS(filepath.Join(storage, broken), os.DirFS(filepath.Join(backups, broken))); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(storage, broken, "data.age"), strings.ToUpper("data of "+broken))
	for _, name := range []string{"data.age", "manifest.json"} {
		info, err := os.Stat(filepath.Join(backups, broken, name))
		if err == nil {
			err = os.Chtimes(filepath.Join(storage, broken, name), info.ModTime(), info.ModTime())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	fails("the copy of "+broken+" is not complete", "push")
	reported(nextTime)
}
