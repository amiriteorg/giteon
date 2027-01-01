// Package record keeps what people and agents have done in a repository. Nobody can change an entry later without anybody
// noticing who has kept a newer one: each entry holds the hash of the one before.
package record

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// What has happened. Some things happen in the forge. Those have one entry before Giteon asks for it, and one after the forge has
// answered, which names the first one. Without that, nobody knows how it ended.
const (
	Allowed     = "allowed"     // an administrator lets an agent work in the repository
	Disallowed  = "disallowed"  // that has ended, before its time
	NewKey      = "new_key"     // the agent's owner has replaced its key
	Given       = "given"       // somebody gives an issue to agents
	Ended       = "ended"       // somebody ends that
	Read        = "read"        // an agent gets the text of the issue
	Pushing     = "pushing"     // an agent pushes
	Pushed      = "pushed"      // and the forge says what it took
	Proposing   = "proposing"   // an agent proposes a commit
	Proposed    = "proposed"    // and this is the pull request
	Unproposed  = "unproposed"  // and that has failed
	Describing  = "describing"  // an agent changes the title or the text of its pull request
	Described   = "described"   // and the forge has done it
	Undescribed = "undescribed" // and the forge has refused
	Merging     = "merging"     // a person merges a proposal
	Merged      = "merged"      // and the forge has done it
	Unmerged    = "unmerged"    // and the forge has refused
)

// Entry has no text that somebody has written, and no name of a person. The forge has those, and decides who may see them.
type Entry struct {
	Repository int64     `json:"repository"` // the forge's number, as with people, issues and pull requests
	Number     int64     `json:"number"`     // in the repository, without gaps
	At         time.Time `json:"at"`
	What       string    `json:"what"`
	Person     int64     `json:"person,omitempty"` // who did it. Otherwise the agent did
	Agent      string    `json:"agent,omitempty"`  // nobody ever gets the name of an agent again
	Agents     []string  `json:"agents,omitempty"` // those that an issue is given to
	Issue      int64     `json:"issue,omitempty"`
	Pull       int64     `json:"pull_request,omitempty"`
	Branch     string    `json:"branch,omitempty"`
	Into       string    `json:"into,omitempty"` // the branch that the work is for
	Commit     string    `json:"commit,omitempty"`
	Refs       []Ref     `json:"refs,omitempty"`
	Ends       []int64   `json:"ends,omitempty"` // the numbers of the entries that say how this began
	Until      time.Time `json:"until,omitzero"`
	Previous   string    `json:"previous"` // the hash of the entry before, empty for the first
}

// began is the number of the first entry about this.
func (e Entry) began() int64 {
	if len(e.Ends) > 0 {
		return e.Ends[0]
	}
	return e.Number
}

// Ref is a branch in a push. Before is missing if it is new, and After if it is deleted.
type Ref struct {
	Name   string `json:"name"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
	Taken  *bool  `json:"taken,omitempty"` // whether the forge took it, once it has said so
}

// Add writes down what happens, in the transaction that does it. That has to be nearly the last thing in the transaction: others that
// write down something for the same repository wait for its end.
func Add(ctx context.Context, tx pgx.Tx, repository int64, e Entry) error {
	_, err := Begin(ctx, tx, repository, e)
	return err
}

// Begin is Add for something whose end comes later. It returns the number for that.
func Begin(ctx context.Context, tx pgx.Tx, repository int64, e Entry) (number int64, err error) {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('records of ' || $1::bigint, 0))", repository); err != nil {
		return 0, err
	}
	var last []byte
	err = tx.QueryRow(ctx, "SELECT number, hash, clock_timestamp() FROM records WHERE repository_id = $1 ORDER BY number DESC LIMIT 1", repository).Scan(&e.Number, &last, &e.At)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&e.At)
	}
	if err != nil {
		return 0, err
	}
	e.Repository, e.Number, e.At, e.Previous = repository, e.Number+1, e.At.UTC(), hex.EncodeToString(last)
	if !e.Until.IsZero() {
		e.Until = e.Until.UTC()
	}
	branches := []string{}
	if e.Branch != "" {
		branches = append(branches, e.Branch)
	}
	for _, r := range e.Refs {
		branches = append(branches, r.Name)
	}
	var text bytes.Buffer
	write := json.NewEncoder(&text)
	write.SetEscapeHTML(false)
	if err := write.Encode(e); err != nil {
		return 0, err
	}
	body := bytes.TrimSuffix(text.Bytes(), []byte("\n"))
	hash := sha256.Sum256(body)
	var issue *int64
	if e.Issue > 0 {
		issue = &e.Issue
	}
	_, err = tx.Exec(ctx, "INSERT INTO records (repository_id, number, began, issue, branches, entry, hash) VALUES ($1, $2, $3, $4, $5, $6, $7)",
		repository, e.Number, e.began(), issue, branches, string(body), hash[:])
	return e.Number, err
}

// Querier is a pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// span says that the pushes to a branch that began between two entries belong to an issue.
type span struct {
	branch        string
	after, before int64
}

// spans finds them. A push belongs to the issue for which the branch is proposed next, or was last. An agent can use the same one for
// another issue later, and each keeps its own. What ends later than something else belongs to where it began.
func spans(ctx context.Context, db Querier, repository, issue int64) (list []span, err error) {
	rows, err := db.Query(ctx, `SELECT branch, began, issue FROM records, unnest(branches) AS branch WHERE repository_id = $1 AND issue IS NOT NULL
		AND branches && ARRAY(SELECT DISTINCT unnest(branches) FROM records WHERE repository_id = $1 AND issue = $2) ORDER BY branch, began`, repository, issue)
	if err != nil {
		return nil, err
	}
	var branch, before string // the one of the row before this
	var began, last, whose, was int64
	end := func() {
		if was == issue {
			list[len(list)-1].before = math.MaxInt64
		}
	}
	_, err = pgx.ForEachRow(rows, []any{&branch, &began, &whose}, func() error {
		if branch != before {
			end()
			before, last, was = branch, 0, 0
		}
		if whose == issue && was == issue {
			list[len(list)-1].before = began
		} else if whose == issue {
			list = append(list, span{branch, last, began})
		}
		last, was = began, whose
		return nil
	})
	if err == nil {
		end()
	}
	return list, err
}

// Of returns the last entries about an issue and the pushes that belong to it, the oldest first. Of a push, it only has the branches that
// do. More says that there are older entries.
func Of(ctx context.Context, db Querier, repository, issue int64, most int) (list []Entry, more bool, err error) {
	its, err := spans(ctx, db, repository, issue)
	if err != nil {
		return nil, false, err
	}
	branches, after, before := make([]string, len(its)), make([]int64, len(its)), make([]int64, len(its))
	for i, s := range its {
		branches[i], after[i], before[i] = s.branch, s.after, s.before
	}
	// Without the OFFSET, the database would read all numbers of the repository, and there can be millions. Few entries are about a branch.
	rows, err := db.Query(ctx, `WITH found AS (
			(SELECT number FROM records WHERE repository_id = $1 AND issue = $2 ORDER BY number DESC LIMIT $6)
			UNION SELECT p.number FROM unnest($3::text[], $4::bigint[], $5::bigint[]) AS s(branch, after, before), LATERAL (SELECT number FROM (
				SELECT number, began FROM records WHERE repository_id = $1 AND issue IS NULL AND branches @> ARRAY[s.branch] OFFSET 0
			) WHERE began > s.after AND began < s.before ORDER BY number DESC LIMIT $6) AS p)
		SELECT entry FROM records WHERE repository_id = $1 AND number = ANY(ARRAY(SELECT number FROM found ORDER BY number DESC LIMIT $6)) ORDER BY number DESC`,
		repository, issue, branches, after, before, most+1)
	if err != nil {
		return nil, false, err
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, false, err
	}
	if more = len(texts) > most; more {
		texts = texts[:most]
	}
	list = make([]Entry, len(texts))
	for i, text := range texts {
		e := &list[len(list)-1-i]
		if err := json.Unmarshal([]byte(text), e); err != nil {
			return nil, false, fmt.Errorf("an entry of the repository %d: %w", repository, err)
		}
		e.Refs = slices.DeleteFunc(e.Refs, func(r Ref) bool {
			return !slices.ContainsFunc(its, func(s span) bool { return s.branch == r.Name && s.after < e.began() && e.began() < s.before })
		})
	}
	return list, more, nil
}

// A line of a copy is {"hash":"<64 digits>","entry":<the entry>}. The hash is that of the bytes of the entry, as they are there.
const (
	begins = `{"hash":"`
	middle = `","entry":`

	// So much is read at once. A slow reader doesn't keep a connection to the database, and long entries don't fill the memory.
	some, much = 500, 256 << 10 // entries, bytes
)

// Copy writes all entries of a repository after a number, each in a line.
func Copy(ctx context.Context, w io.Writer, db Querier, repository, after int64) error {
	for {
		rows, err := db.Query(ctx, `SELECT number, hash, entry FROM (
				SELECT number, hash, entry, sum(octet_length(entry)) OVER (ORDER BY number) - octet_length(entry) AS before
				FROM (SELECT * FROM records WHERE repository_id = $1 AND number > $2 ORDER BY number LIMIT $3)
			) WHERE before < $4 ORDER BY number`, repository, after, some, much)
		if err != nil {
			return err
		}
		var b bytes.Buffer
		var hash []byte
		var entry string
		tag, err := pgx.ForEachRow(rows, []any{&after, &hash, &entry}, func() error {
			b.WriteString(begins + hex.EncodeToString(hash) + middle + entry + "}\n")
			return nil
		})
		if err != nil || tag.RowsAffected() == 0 {
			return err
		} else if _, err := w.Write(b.Bytes()); err != nil {
			return err
		}
	}
}

// ErrChanged means that a copy isn't what Giteon has written down.
var ErrChanged = errors.New("the record was changed")

// Check reads a copy and returns its last number and hash. Entries must follow each other without a gap. If the copy doesn't begin with
// the first one, known has to be the hash of the one before.
func Check(r io.Reader, known string) (number int64, hash string, err error) {
	lines := bufio.NewScanner(r)
	lines.Buffer(nil, 1<<20)
	for hash = known; lines.Scan(); {
		line := lines.Bytes()
		const from = len(begins) + 2*sha256.Size + len(middle)
		if len(line) <= from || !bytes.HasPrefix(line, []byte(begins)) || string(line[from-len(middle):from]) != middle || line[len(line)-1] != '}' {
			return number, hash, fmt.Errorf("%w: after entry %d comes a line that isn't one", ErrChanged, number)
		}
		said, body := string(line[len(begins):from-len(middle)]), line[from:len(line)-1]
		var e Entry
		if err := json.Unmarshal(body, &e); err != nil {
			return number, hash, fmt.Errorf("%w: after entry %d comes something else: %w", ErrChanged, number, err)
		}
		if sum := sha256.Sum256(body); hex.EncodeToString(sum[:]) != said {
			return number, hash, fmt.Errorf("%w: entry %d doesn't have its hash", ErrChanged, e.Number)
		} else if e.Previous != hash || number > 0 && e.Number != number+1 || (e.Number == 1) != (e.Previous == "") {
			return number, hash, fmt.Errorf("%w: entry %d doesn't follow entry %d", ErrChanged, e.Number, number)
		}
		number, hash = e.Number, said
	}
	return number, hash, lines.Err()
}
