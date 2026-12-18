package app

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DaanvS151/wastegate/internal/listing"
)

// The action log keeps every change Wastegate makes to Azure on this PC: what
// changed, when, by whom, blob by blob. It survives restarts, and it is what
// undo works from: tiers go back, deleted data comes back from soft delete or
// versions, uploaded files go away again, an edit's earlier text returns and a
// lifecycle policy is put back as it was.
//
// log.jsonl holds one line per state of an action (started, finished, undone):
// the last line for an ID is its state. <id>.jsonl holds the action's changes.

type protection struct {
	Known               bool `json:"known"` // read from Resource Manager; otherwise only soft delete is known
	SoftDelete          bool `json:"softDelete"`
	Days                int  `json:"days,omitempty"`
	Versioning          bool `json:"versioning"`
	ContainerSoftDelete bool `json:"containerSoftDelete"`
	ContainerDays       int  `json:"containerDays,omitempty"`
	HNS                 bool `json:"hns"`
}

type action struct {
	ID        string      `json:"id"`
	Kind      string      `json:"kind"` // delete, tier, upload, edit, lifecycle, undo
	Title     string      `json:"title"`
	Account   string      `json:"account"`
	Endpoint  string      `json:"endpoint"`
	Who       string      `json:"who"`
	Started   time.Time   `json:"started"`
	Ended     time.Time   `json:"ended,omitzero"`
	Status    string      `json:"status"` // running, done, failed, canceled, interrupted
	Done      int64       `json:"done"`
	Failed    int64       `json:"failed"`
	Skipped   int64       `json:"skipped"`
	Bytes     int64       `json:"bytes"`
	Message   string      `json:"message,omitempty"`
	Errors    []string    `json:"errors,omitempty"`
	Items     []opItem    `json:"items,omitempty"` // what was asked for (the first 20)
	Tier      string      `json:"tier,omitempty"`
	TierOpts  *tierOpts   `json:"tierOpts,omitempty"`
	Protect   *protection `json:"protect,omitempty"`
	Changes   int64       `json:"changes"`             // lines in <id>.jsonl
	Kept      bool        `json:"kept,omitempty"`      // edit: the content before was kept somewhere
	AccountID string      `json:"accountId,omitempty"` // Resource Manager's ID, when known
	Baseline  *baseline   `json:"baseline,omitempty"`  // the account as Azure Monitor saw it just before
	UndoOf    string      `json:"undoOf,omitempty"`
	UndoneBy  string      `json:"undoneBy,omitempty"`
	LogError  string      `json:"logError,omitempty"` // the changes couldn't all be written down
}

// change is one thing an action changed.
type change struct {
	Cont       string          `json:"c"`
	Name       string          `json:"n,omitempty"`
	Kind       string          `json:"k,omitempty"` // "" a blob, "dir", "container", "policy"
	Size       int64           `json:"s,omitempty"`
	From       string          `json:"from,omitempty"` // tier before
	To         string          `json:"to,omitempty"`   // tier after
	DeletionID string          `json:"did,omitempty"`  // Data Lake soft delete
	Version    string          `json:"ver,omitempty"`  // the content before, kept as this version
	Snapshot   string          `json:"snap,omitempty"` // the content before, kept as this snapshot
	SoftKept   bool            `json:"soft,omitempty"` // the content before, kept as a soft-deleted snapshot
	ETag       string          `json:"etag,omitempty"` // what Wastegate wrote: undo only while it's still this
	MD5        string          `json:"md5,omitempty"`  // upload: the content's MD5, which outlives a restore that changes the ETag
	Replaced   bool            `json:"replaced,omitempty"`
	Policy     json.RawMessage `json:"policy,omitempty"` // lifecycle: the policy before
	After      json.RawMessage `json:"after,omitempty"`  // lifecycle: the policy written
	NoPolicy   bool            `json:"noPolicy,omitempty"`
	When       time.Time       `json:"t,omitzero"`
}

type actionLog struct {
	mu  sync.Mutex
	dir string
	seq atomic.Int64
	// running holds the actions in progress, so a list shows their counts live.
	running map[string]*actionRec
	// compactAt is the size log.jsonl may reach before it's compacted again:
	// twice what the last compaction kept, so a log of many kept actions isn't
	// rewritten on every change.
	compactAt int64
}

// actionsDir is where the log lives: next to the exe in portable mode, otherwise
// the user's (roaming) settings folder, beside the settings.
func actionsDir() string {
	if d := os.Getenv("WASTEGATE_ACTIONS_DIR"); d != "" { // tests, or a folder of your choice
		return d
	}
	if exe, err := os.Executable(); err == nil {
		if dir := filepath.Dir(exe); fileExists(filepath.Join(dir, "wastegate.json")) {
			return filepath.Join(dir, "wastegate-actions")
		}
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "Wastegate", "actions")
}

func newActionLog(dir string) *actionLog {
	l := &actionLog{dir: dir, running: map[string]*actionRec{}}
	l.markInterrupted()
	return l
}

// actionRec is an action in progress.
type actionRec struct {
	log    *actionLog
	mu     sync.Mutex
	a      action
	f      *os.File
	w      *bufio.Writer
	synced time.Time // last fsync of the changes file
	stop   func()    // stops the change when its record can't be written
}

// begin starts recording a change. Check ready before making it: a change
// without its record couldn't be reviewed or undone, so it mustn't start.
func (l *actionLog) begin(a action) *actionRec {
	// Time, then a sequence and random part: unique even with two copies of
	// the app sharing one log folder.
	rnd := make([]byte, 4)
	cryptoRand(rnd)
	a.ID = time.Now().UTC().Format("20060102-150405") + "-" + strconv.FormatInt(l.seq.Add(1), 10) + "-" + hex.EncodeToString(rnd)
	a.Started = time.Now()
	a.Status = "running"
	if len(a.Items) > 20 {
		a.Items = a.Items[:20]
	}
	r := &actionRec{log: l, a: a}
	if l.dir != "" {
		if err := os.MkdirAll(l.dir, 0o700); err != nil {
			r.a.LogError = err.Error()
		} else if f, err := os.OpenFile(filepath.Join(l.dir, a.ID+".jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err != nil {
			r.a.LogError = err.Error()
		} else {
			r.f, r.w, r.synced = f, bufio.NewWriterSize(f, 64<<10), time.Now()
		}
	} else {
		r.a.LogError = "no folder to keep the action log in"
	}
	l.mu.Lock()
	l.running[r.a.ID] = r
	l.mu.Unlock()
	if err := l.write(r.a); err != nil && r.a.LogError == "" {
		r.a.LogError = err.Error()
	}
	return r
}

// ready says whether the change can be recorded: nil, or why not.
func (r *actionRec) ready() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.w == nil || r.a.LogError != "" {
		return fmt.Errorf("the action log can't be written (%s), so nothing was changed", firstNonEmpty(r.a.LogError, "not open"))
	}
	return nil
}

// abandon drops a change that never started: its log entry says so.
func (r *actionRec) abandon(why string) {
	r.finish(nil, jobEnd{status: "failed", message: why})
}

// record writes down one change, as soon as it's made: to the file at once,
// and to disk every couple of seconds. If it can't be written, the job stops:
// changes go no further than their record. Safe from many goroutines.
func (r *actionRec) record(ch change) {
	if r == nil {
		return
	}
	if ch.When.IsZero() {
		ch.When = time.Now()
	}
	b, _ := json.Marshal(ch)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.a.Changes++
	if r.w == nil {
		return
	}
	r.w.Write(b)
	r.w.WriteByte('\n')
	err := r.w.Flush()
	if err == nil && time.Since(r.synced) > 2*time.Second {
		err, r.synced = r.f.Sync(), time.Now()
	}
	if err != nil && r.a.LogError == "" {
		r.a.LogError = err.Error()
		if r.stop != nil {
			r.stop()
		}
	}
}

// jobEnd is how a change ended, as its record keeps it. The zero value is a
// change done now.
type jobEnd struct {
	status, message string
	at              time.Time
}

// finish closes the record with how the change ended, and the job's counts.
func (r *actionRec) finish(j *job, e jobEnd) {
	if r == nil {
		return
	}
	if e.status == "" {
		e.status = "done"
	}
	if e.at.IsZero() {
		e.at = time.Now()
	}
	r.mu.Lock()
	if r.w != nil {
		err := r.w.Flush()
		if err == nil {
			err = r.f.Sync()
		}
		if err != nil && r.a.LogError == "" {
			r.a.LogError = err.Error()
		}
		r.f.Close()
		r.w, r.f = nil, nil
	}
	if j != nil {
		j.mu.Lock()
		r.a.Done, r.a.Failed, r.a.Skipped, r.a.Bytes = j.Done, j.Failed, j.Skipped, j.Bytes
		r.a.Errors = slices.Clone(j.Errors)
		j.mu.Unlock()
		r.a.Message = e.message
	} else if e.message != "" {
		r.a.Message = e.message
	}
	r.a.Status, r.a.Ended = e.status, e.at
	a := r.a
	r.mu.Unlock()
	r.log.mu.Lock()
	delete(r.log.running, a.ID)
	r.log.mu.Unlock()
	r.log.write(a)
}

func (r *actionRec) setTitle(t string) {
	r.mu.Lock()
	r.a.Title = t
	r.mu.Unlock()
}

// setKept says whether an edit's earlier content was kept somewhere, known
// only once it's saved.
func (r *actionRec) setKept(k bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.a.Kept = k
	r.mu.Unlock()
}

func (r *actionRec) logError() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.a.LogError
}

func (r *actionRec) id() string {
	if r == nil {
		return ""
	}
	return r.a.ID
}

// write appends the action's state to log.jsonl, synced to disk, and compacts
// the file when it has grown.
func (l *actionLog) write(a action) error {
	if l.dir == "" {
		return errors.New("no folder to keep the action log in")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return err
	}
	p := filepath.Join(l.dir, "log.jsonl")
	b, _ := json.Marshal(a)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if fi, serr := os.Stat(p); serr == nil && fi.Size() > max(4<<20, l.compactAt) {
		l.compactLocked()
	}
	return err
}

// History keeps the newest keepActions actions, and older ones for up to
// keepUndoable while they can still be undone: soft delete keeps data for at
// most a year. An action dropped loses its changes file, so its undo too.
const (
	keepActions  = 2000
	keepUndoable = 365 * 24 * time.Hour
)

// compactLocked keeps the last state of the actions History keeps and drops
// the rest, with their change files.
func (l *actionLog) compactLocked() {
	all := l.readLocked()
	keep := make([]action, 0, min(len(all), keepActions))
	for i, a := range all {
		if i < keepActions || time.Since(a.Started) < keepUndoable && planUndo(a).OK {
			keep = append(keep, a)
		} else {
			os.Remove(filepath.Join(l.dir, a.ID+".jsonl"))
		}
	}
	p := filepath.Join(l.dir, "log.jsonl")
	tmp := p + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return
	}
	w := bufio.NewWriter(f)
	for i := len(keep) - 1; i >= 0; i-- {
		b, _ := json.Marshal(keep[i])
		w.Write(append(b, '\n'))
	}
	// On disk before it replaces the log: a power cut mustn't leave it empty.
	if w.Flush() == nil && f.Sync() == nil && f.Close() == nil {
		os.Rename(tmp, p)
		if fi, err := os.Stat(p); err == nil {
			l.compactAt = 2 * fi.Size()
		}
	} else {
		f.Close()
		os.Remove(tmp)
	}
}

// readLocked returns the last state of every action, newest first.
func (l *actionLog) readLocked() []action {
	f, err := os.Open(filepath.Join(l.dir, "log.jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	last := map[string]action{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for sc.Scan() {
		var a action
		if json.Unmarshal(sc.Bytes(), &a) == nil && a.ID != "" {
			last[a.ID] = a
		}
	}
	out := make([]action, 0, len(last))
	for _, a := range last {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.After(out[j].Started) })
	return out
}

func (l *actionLog) list() []action {
	if l.dir == "" {
		return nil
	}
	l.mu.Lock()
	out := l.readLocked()
	for i, a := range out {
		if r := l.running[a.ID]; r != nil {
			r.mu.Lock()
			out[i].Changes = r.a.Changes
			r.mu.Unlock()
		}
	}
	l.mu.Unlock()
	return out
}

func (l *actionLog) get(id string) (action, bool) {
	for _, a := range l.list() {
		if a.ID == id {
			return a, true
		}
	}
	return action{}, false
}

// changes reads an action's changes, at most limit of them (0: all).
func (l *actionLog) changes(id string, limit int) ([]change, error) {
	if l.dir == "" || strings.ContainsAny(id, `/\.`) {
		return nil, errors.New("no such action")
	}
	f, err := os.Open(filepath.Join(l.dir, id+".jsonl"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []change
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		var ch change
		if json.Unmarshal(sc.Bytes(), &ch) == nil {
			out = append(out, ch)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, sc.Err()
}

// markInterrupted closes actions left running by a Wastegate that stopped.
func (l *actionLog) markInterrupted() {
	if l.dir == "" {
		return
	}
	for _, a := range l.list() {
		if a.Status == "running" {
			a.Status = "interrupted"
			a.Message = "Wastegate stopped before this finished: the changes listed are the ones made."
			if ch, err := l.changes(a.ID, 0); err == nil {
				a.Changes = int64(len(ch))
			}
			l.write(a)
		}
	}
}

// ---------- recording, from the app ----------

// who names the signed-in identity, or the kind of key used.
func (a *app) who() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.ident != nil && (a.ident.Name != "" || a.ident.User != "") {
		if a.ident.User != "" && a.ident.Name != "" && a.ident.User != a.ident.Name {
			return a.ident.Name + " (" + a.ident.User + ")"
		}
		return firstNonEmpty(a.ident.User, a.ident.Name)
	}
	return firstNonEmpty(methodNames[a.spec.Method], "unknown")
}

func protectionOf(conn *connection) *protection {
	p := &protection{HNS: conn.HNS}
	if s := conn.Svc; s != nil {
		p.Known = s.Source == "arm"
		p.SoftDelete, p.Days, p.Versioning = s.SoftDelete, s.SoftDeleteDays, s.Versioning
		p.ContainerSoftDelete, p.ContainerDays = s.ContainerSoftDelete, s.ContainerDays
	}
	return p
}

// beginAction starts recording a change to conn's account.
func (a *app) beginAction(conn *connection, x action) *actionRec {
	x.Account, x.Endpoint, x.Who, x.Protect = conn.Account, conn.client.base, a.who(), protectionOf(conn)
	if conn.Info != nil {
		x.AccountID = conn.Info.ID
	}
	if conn.fallback.usingKey() {
		x.Who += " · with the account key"
	}
	return a.actions.begin(x)
}

// writable refuses changes where Wastegate only reads: OneLake.
func writable(conn *connection) error {
	if conn == nil {
		return errors.New("connect first")
	}
	return readOnly(conn)
}

// ---------- undo ----------

// undoPlan says whether and how an action can be undone.
type undoPlan struct {
	OK      bool   `json:"ok"`
	Label   string `json:"label,omitempty"`
	Why     string `json:"why,omitempty"`   // why not, or what limits it
	Until   string `json:"until,omitempty"` // RFC 3339: restorable until
	Archive bool   `json:"archive,omitempty"`
}

func planUndo(a action) undoPlan {
	switch {
	case a.Status == "running":
		return undoPlan{Why: "Still running."}
	case a.UndoneBy != "":
		return undoPlan{Why: "Undone already."}
	case a.Kind == "undo":
		return undoPlan{Why: "An undo isn't undone; do the original again if needed."}
	case a.Changes == 0:
		return undoPlan{Why: "Nothing was changed."}
	}
	p := a.Protect
	if p == nil {
		p = &protection{}
	}
	switch a.Kind {
	case "tier":
		lbl := "Put the blobs back in their earlier tiers"
		return undoPlan{OK: true, Label: lbl, Archive: a.Tier == "Archive"}
	case "delete":
		if p.HNS && !p.SoftDelete && p.Known {
			return undoPlan{Why: "Soft delete was off on this account, so the deleted data is gone for good."}
		}
		if !p.HNS && !p.SoftDelete && !p.Versioning && p.Known {
			return undoPlan{Why: "Soft delete and versioning were off on this account, so the deleted data is gone for good."}
		}
		pl := undoPlan{OK: true, Label: "Restore what was deleted"}
		if days := p.Days; p.SoftDelete && days > 0 && !(p.Versioning && !p.HNS) {
			until := a.Ended.AddDate(0, 0, days)
			if a.Ended.IsZero() {
				until = a.Started.AddDate(0, 0, days)
			}
			if time.Now().After(until) {
				return undoPlan{Why: fmt.Sprintf("Soft delete kept it for %d days, until %s: it's gone now.", days, until.Format("2 Jan 2006 15:04"))}
			}
			pl.Until = until.Format(time.RFC3339)
		}
		if !p.Known {
			pl.Why = "Works only if soft delete or versioning was on when it was deleted."
		}
		return pl
	case "upload":
		return undoPlan{OK: true, Label: "Remove the files this upload created", Why: "Files it replaced keep their new content: their earlier content is a previous version or soft-deleted snapshot, if the account kept one."}
	case "edit":
		if !a.Kept {
			why := "No copy of the earlier text was kept: no versioning, soft delete or snapshot."
			if p.HNS {
				why = "Data Lake accounts keep no copy of what a save overwrites, so the earlier text is gone."
			}
			return undoPlan{Why: why}
		}
		return undoPlan{OK: true, Label: "Put the earlier text back"}
	case "lifecycle":
		return undoPlan{OK: true, Label: "Put the lifecycle policy back as it was"}
	}
	return undoPlan{Why: "This kind of change can't be undone here."}
}

type actionView struct {
	action
	Undo undoPlan `json:"undo"`
}

func (a *app) apiActions(w http.ResponseWriter, r *http.Request) {
	list := a.actions.list()
	out := make([]actionView, 0, len(list))
	for _, x := range list {
		out = append(out, actionView{x, planUndo(x)})
	}
	writeJSONResp(w, map[string]any{"actions": out, "dir": a.actions.dir})
}

func (a *app) apiActionChanges(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	act, ok := a.actions.get(id)
	if !ok {
		fail(w, 404, errors.New("no such action"))
		return
	}
	if r.URL.Query().Get("format") == "csv" {
		ch, err := a.actions.changes(id, 0)
		if err != nil {
			fail(w, 500, err)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="wastegate-`+id+`.csv"`)
		bw := bufio.NewWriter(w)
		bw.WriteString("\ufefftime,account,container,path,kind,size,from,to,note\n")
		for _, c := range ch {
			note := ""
			switch {
			case c.Replaced:
				note = "replaced an existing file"
			case c.DeletionID != "":
				note = "deletion id " + c.DeletionID
			case c.Version != "":
				note = "earlier content kept as version " + c.Version
			case c.Snapshot != "":
				note = "earlier content kept as snapshot " + c.Snapshot
			}
			fmt.Fprintf(bw, "%s,%s,%s,%s,%s,%d,%s,%s,%s\n", c.When.UTC().Format(time.RFC3339), csvField(act.Account), csvField(c.Cont), csvField(c.Name),
				firstNonEmpty(c.Kind, "blob"), c.Size, c.From, c.To, csvField(note))
		}
		bw.Flush()
		return
	}
	ch, err := a.actions.changes(id, 500)
	if err != nil && !os.IsNotExist(err) {
		fail(w, 500, err)
		return
	}
	writeJSONResp(w, map[string]any{"action": actionView{act, planUndo(act)}, "changes": ch})
}

func csvField(s string) string {
	if strings.ContainsAny(s, ",\"\n\r") || strings.HasPrefix(s, "=") || strings.HasPrefix(s, "+") || strings.HasPrefix(s, "-") || strings.HasPrefix(s, "@") {
		if strings.ContainsAny(s[:1], "=+-@") {
			s = "'" + s
		}
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

// apiActionUndo starts undoing an action, as a job of its own that is logged too.
func (a *app) apiActionUndo(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID       string `json:"id"`
		Priority string `json:"priority"` // for blobs leaving Archive
	}
	if err := readBody(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	act, ok := a.actions.get(req.ID)
	if !ok {
		fail(w, 404, errors.New("no such action"))
		return
	}
	if pl := planUndo(act); !pl.OK {
		fail(w, 409, errors.New(pl.Why))
		return
	}
	a.mu.RLock()
	conn := a.conn
	a.mu.RUnlock()
	if err := writable(conn); err != nil {
		fail(w, 403, err)
		return
	}
	if conn.Account != act.Account || conn.client.base != act.Endpoint {
		fail(w, 409, fmt.Errorf("open %s first: undo works on the account the change was made in", act.Account))
		return
	}
	changes, err := a.actions.changes(act.ID, 0)
	if err != nil {
		fail(w, 500, fmt.Errorf("the action's changes can't be read: %w", err))
		return
	}
	if req.Priority != "High" {
		req.Priority = "Standard"
	}
	rec := a.beginAction(conn, action{Kind: "undo", Title: "Undo: " + act.Title, UndoOf: act.ID})
	var total, bytes int64
	for _, c := range changes {
		total++
		bytes += c.Size
	}
	j := a.jobs.startWith("undo", "Undo: "+act.Title, total, bytes, rec, func(ctx context.Context, j *job) error {
		var err error
		switch act.Kind {
		case "tier":
			err = a.undoTier(ctx, j, conn, changes, req.Priority, rec)
		case "delete":
			err = a.undoDelete(ctx, j, conn, act, changes, rec)
		case "upload":
			err = a.undoUpload(ctx, j, conn, act, changes, rec)
		case "edit":
			err = a.undoEdit(ctx, j, conn, changes, rec)
		case "lifecycle":
			err = a.undoLifecycle(ctx, j, conn, changes, rec)
		default:
			err = errors.New("this kind of change can't be undone")
		}
		return err
	})
	// The original is marked undone only when the undo did all it could: after
	// a failed, stopped or partial undo it can be undone again, and what the
	// first attempt put back counts as done.
	go func() {
		j.wait()
		j.mu.Lock()
		complete := j.Status == "done" && j.Failed == 0
		j.mu.Unlock()
		if complete {
			act.UndoneBy = rec.id()
			a.actions.write(act)
		}
		a.hub.send(map[string]any{"type": "actions"})
	}()
	writeJSONResp(w, map[string]string{"id": j.ID, "action": rec.id()})
}

// undoTier puts each blob back in the tier it had, if it's still where
// Wastegate put it.
func (a *app) undoTier(ctx context.Context, j *job, conn *connection, changes []change, priority string, rec *actionRec) error {
	c := conn.client
	p := newPool(16)
	var ch treeChange
	var left leftAlone
	defer left.say(j, "tier since")
	seen := map[string]bool{}
	for _, x := range changes {
		if ctx.Err() != nil {
			break
		}
		if d := parentOf(opItem{Cont: x.Cont, Path: x.Name}); !seen[d.Cont+"/"+d.Path] {
			seen[d.Cont+"/"+d.Path] = true
			ch.shallow = append(ch.shallow, d)
		}
		if x.From == "" || listing.TierCode(x.From) == 0 || listing.TierCode(x.From) == 5 {
			j.skip(x.Size)
			continue
		}
		p.Go(ctx, func() {
			h, err := c.blobProps(ctx, x.Cont, x.Name)
			if err != nil {
				if statusOf(err) == 404 {
					j.skip(x.Size)
					return
				}
				j.failOne(x.Name, err)
				return
			}
			if h.Get("x-ms-access-tier") == x.From && !strings.HasPrefix(h.Get("x-ms-archive-status"), "rehydrate-pending") {
				j.skip(x.Size) // back already: an earlier undo put it there
				return
			}
			if h.Get("x-ms-access-tier") != x.To || strings.HasPrefix(h.Get("x-ms-archive-status"), "rehydrate-pending") {
				j.skip(x.Size) // changed since, or still on its way out of Archive
				left.add(x.Name)
				return
			}
			pr := ""
			if x.To == "Archive" {
				pr = priority
			}
			if err := c.setTier(ctx, x.Cont, x.Name, x.From, pr); err != nil {
				j.failOne(x.Name, err)
				return
			}
			rec.record(change{Cont: x.Cont, Name: x.Name, Size: x.Size, From: x.To, To: x.From})
			j.add(1, x.Size)
		})
	}
	p.Wait()
	a.applyChange(context.Background(), ch)
	return nil
}

// undoDelete restores deleted containers, folders and blobs, containers first.
func (a *app) undoDelete(ctx context.Context, j *job, conn *connection, act action, changes []change, rec *actionRec) error {
	c := conn.client
	var ch treeChange
	order := func(x change) int {
		switch x.Kind {
		case "container":
			return 0
		case "dir":
			return 1
		}
		return 2
	}
	sort.SliceStable(changes, func(i, k int) bool { return order(changes[i]) < order(changes[k]) })
	conts := map[string]bool{}
	for _, x := range changes {
		if x.Kind == "container" {
			conts[x.Cont] = true
		}
	}
	// Data Lake deletes made before IDs were recorded, or whose ID went missing:
	// find them among the deleted paths.
	lookup := map[string][]deletedPath{}
	findID := func(x change) string {
		if x.DeletionID != "" {
			return x.DeletionID
		}
		if _, ok := lookup[x.Cont]; !ok {
			lookup[x.Cont], _ = c.deletedPaths(ctx, x.Cont, "")
		}
		best, bestT := "", time.Time{}
		for _, d := range lookup[x.Cont] {
			t, _ := http.ParseTime(d.Deleted)
			if d.Name == x.Name && (best == "" || t.After(bestT)) && !t.Before(act.Started.Add(-time.Minute)) {
				best, bestT = d.DeletionID, t
			}
		}
		return best
	}
	p := newPool(16)
	stage := -1
	for _, x := range changes {
		if ctx.Err() != nil {
			break
		}
		if o := order(x); o != stage { // each stage finishes before the next starts
			p.Wait()
			stage = o
		}
		if x.Kind != "container" && conts[x.Cont] {
			j.skip(x.Size) // came back with its container
			continue
		}
		switch x.Kind {
		case "container":
			if _, err := c.containerProps(ctx, x.Cont); err == nil {
				j.skip(x.Size) // back already: an earlier undo restored it
				continue
			}
			ver, err := c.deletedContainer(ctx, x.Cont)
			if err == nil && ver == "" {
				err = errors.New("not in soft delete any more (or container soft delete was off)")
			}
			if err == nil {
				err = c.restoreContainer(ctx, x.Cont, ver)
			}
			if err != nil {
				j.failOne(x.Cont, err)
				continue
			}
			rec.record(change{Cont: x.Cont, Kind: "container", Size: x.Size})
			j.add(1, x.Size)
			ch.deep = append(ch.deep, opItem{Cont: x.Cont, Kind: "container"})
			a.addContainer(x.Cont)
		case "dir":
			if _, err := c.blobProps(ctx, x.Cont, x.Name); err == nil {
				j.skip(x.Size) // back already
				continue
			}
			id := findID(x)
			if id == "" {
				j.failOne(x.Name, errors.New("not in soft delete any more"))
				continue
			}
			if err := c.undeletePath(ctx, x.Cont, x.Name, id); err != nil {
				j.failOne(x.Name, err)
				continue
			}
			rec.record(change{Cont: x.Cont, Name: x.Name, Kind: "dir", Size: x.Size})
			j.add(1, x.Size)
			ch.deep = append(ch.deep, a.nearestKnown(x.Cont, path0(x.Name)))
		default:
			ch.deep = append(ch.deep, a.nearestKnown(x.Cont, path0(x.Name)))
			if act.Protect != nil && act.Protect.HNS {
				id := findID(x)
				p.Go(ctx, func() {
					if _, err := c.blobProps(ctx, x.Cont, x.Name); err == nil {
						j.skip(x.Size) // back already
						return
					}
					if id == "" {
						j.failOne(x.Name, errors.New("not in soft delete any more"))
						return
					}
					if err := c.undeletePath(ctx, x.Cont, x.Name, id); err != nil {
						j.failOne(x.Name, err)
						return
					}
					rec.record(change{Cont: x.Cont, Name: x.Name, Size: x.Size})
					j.add(1, x.Size)
				})
				continue
			}
			p.Go(ctx, func() {
				if err := restoreBlob(ctx, c, x.Cont, x.Name); err != nil {
					if errors.Is(err, errExistsAgain) {
						j.skip(x.Size)
						return
					}
					j.failOne(x.Name, err)
					return
				}
				rec.record(change{Cont: x.Cont, Name: x.Name, Size: x.Size})
				j.add(1, x.Size)
			})
		}
	}
	p.Wait()
	a.applyChange(context.Background(), ch)
	return nil
}

// addContainer puts a restored container back in the tree, to be listed again.
func (a *app) addContainer(cont string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.res == nil || a.res.root.kind != kindAccount {
		return
	}
	if n, _ := find(a.res.root, cont, ""); n != nil {
		return
	}
	a.res.root.dirs = append(a.res.root.dirs, &node{name: cont, kind: kindContainer, parent: a.res.root, cont: cont})
}

// nearestKnown is the closest folder at or above p that the tree still has: what
// to list again when something comes back below it.
func (a *app) nearestKnown(cont, p string) opItem {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for {
		if a.res != nil {
			if n, fi := find(a.res.root, cont, p); n != nil && fi < 0 {
				break
			}
		}
		if p == "" {
			break
		}
		p = path0(p)
	}
	if p == "" {
		return opItem{Cont: cont, Kind: "container"}
	}
	return opItem{Cont: cont, Path: p, Kind: "folder"}
}

// leftAlone collects what an undo left because it changed since, to say so.
type leftAlone struct {
	mu    sync.Mutex
	names []string
	n     int
}

func (l *leftAlone) add(name string) {
	l.mu.Lock()
	l.n++
	if len(l.names) < 5 {
		l.names = append(l.names, name)
	}
	l.mu.Unlock()
}

// say puts the count and the first names in the job's message.
func (l *leftAlone) say(j *job, what string) {
	if l.n == 0 {
		return
	}
	more := ""
	if l.n > len(l.names) {
		more = fmt.Sprintf(" and %d more", l.n-len(l.names))
	}
	j.mu.Lock()
	j.Message = strings.TrimSpace(j.Message + fmt.Sprintf(" Left as they are, because they changed %s: %s%s.", what, strings.Join(l.names, ", "), more))
	j.mu.Unlock()
}

var errExistsAgain = errors.New("a blob of that name exists again: left as it is")

// restoreBlob brings back a deleted blob in a flat account: from soft delete, or
// with versioning on, from its newest previous version.
func restoreBlob(ctx context.Context, c *blobClient, cont, name string) error {
	if _, err := c.blobProps(ctx, cont, name); err == nil {
		return errExistsAgain
	} else if statusOf(err) != 404 {
		return err
	}
	if err := c.undeleteBlob(ctx, cont, name); err != nil && statusOf(err) != 404 {
		return err
	}
	if _, err := c.blobProps(ctx, cont, name); err == nil {
		return nil
	}
	vs, err := c.versions(ctx, cont, name)
	if err != nil {
		return err
	}
	best := ""
	for _, v := range vs {
		if v.VersionID != "" && v.VersionID > best {
			best = v.VersionID
		}
	}
	if best == "" {
		return errors.New("not in soft delete any more, and no previous version")
	}
	return c.restoreVersion(ctx, cont, name, best)
}

// undoUpload removes the files an upload created, while they hold what it wrote.
func (a *app) undoUpload(ctx context.Context, j *job, conn *connection, act action, changes []change, rec *actionRec) error {
	c := conn.client
	p := newPool(16)
	var left leftAlone
	defer left.say(j, "since the upload")
	var ch treeChange
	seen := map[string]bool{}
	for _, x := range changes {
		if ctx.Err() != nil {
			break
		}
		if x.Replaced {
			j.skip(x.Size)
			continue
		}
		if d := parentOf(opItem{Cont: x.Cont, Path: x.Name}); !seen[d.Cont+"/"+d.Path] {
			seen[d.Cont+"/"+d.Path] = true
			ch.deep = append(ch.deep, d)
		}
		p.Go(ctx, func() {
			// Still what the upload wrote? The same ETag, or (after a restore,
			// which gives a blob a new ETag) the same content MD5.
			etag := x.ETag
			if x.MD5 != "" {
				h, err := c.blobProps(ctx, x.Cont, x.Name)
				switch {
				case statusOf(err) == 404:
					j.skip(x.Size)
					return
				case err != nil:
					j.failOne(x.Name, err)
					return
				case h.Get("Content-MD5") != x.MD5 && h.Get("ETag") != x.ETag:
					j.skip(x.Size)
					left.add(x.Name)
					return
				}
				etag = h.Get("ETag")
			}
			did, gone, err := c.deleteBlobID(ctx, x.Cont, x.Name, etag, time.Time{})
			switch {
			case statusOf(err) == 412:
				j.skip(x.Size)
				left.add(x.Name)
			case err != nil:
				j.failOne(x.Name, err)
			case !gone:
				j.skip(x.Size)
			default:
				rec.record(change{Cont: x.Cont, Name: x.Name, Size: x.Size, DeletionID: did})
				j.add(1, x.Size)
			}
		})
	}
	p.Wait()
	if conn.HNS {
		a.removeUploadDirs(ctx, conn.client, act, changes, rec)
	}
	a.applyChange(context.Background(), ch)
	return nil
}

// removeUploadDirs removes the Data Lake folders an upload created for its
// files, now that they are empty: folders made since the upload began, deepest
// first. A folder with anything in it is refused by Azure and stays.
func (a *app) removeUploadDirs(ctx context.Context, c *blobClient, act action, changes []change, rec *actionRec) {
	dirs := map[string]bool{}
	for _, x := range changes {
		if x.Replaced {
			continue
		}
		for d := path0(x.Name); d != ""; d = path0(d) {
			dirs[x.Cont+"\x00"+d] = true
		}
	}
	list := make([]string, 0, len(dirs))
	for k := range dirs {
		list = append(list, k)
	}
	sort.Slice(list, func(i, k int) bool { return strings.Count(list[i], "/") > strings.Count(list[k], "/") })
	since := act.Started.Add(-time.Minute)
	for _, k := range list {
		cont, d, _ := strings.Cut(k, "\x00")
		h, err := c.blobProps(ctx, cont, d)
		if err != nil {
			continue
		}
		made, err := http.ParseTime(h.Get("x-ms-creation-time"))
		if err != nil || made.Before(since) {
			continue // it was there before the upload
		}
		if did, gone, err := c.deleteEmptyDir(ctx, cont, d); err == nil && gone {
			rec.record(change{Cont: cont, Name: d, Kind: "dir", DeletionID: did})
		}
	}
}

// undoEdit writes the text a file had before an edit, while the file still holds
// what the edit wrote.
func (a *app) undoEdit(ctx context.Context, j *job, conn *connection, changes []change, rec *actionRec) error {
	c := conn.client
	var left leftAlone
	defer left.say(j, "since the edit")
	for _, x := range changes {
		var q url.Values
		switch {
		case x.Version != "":
			q = url.Values{"versionid": {x.Version}}
		case x.Snapshot != "":
			q = url.Values{"snapshot": {x.Snapshot}}
		case x.SoftKept:
			snap, err := softKeptSnapshot(ctx, c, x)
			if err != nil {
				j.failOne(x.Name, err)
				continue
			}
			q = url.Values{"snapshot": {snap}}
		default:
			j.failOne(x.Name, errors.New("no copy of the earlier text was kept (no versioning, soft delete or snapshot)"))
			continue
		}
		body, err := c.readAt(ctx, x.Cont, x.Name, q, editMax)
		if err != nil {
			j.failOne(x.Name, fmt.Errorf("the earlier text can't be read: %w", err))
			continue
		}
		bom := len(body) >= 3 && body[0] == 0xEF && body[1] == 0xBB && body[2] == 0xBF
		if bom {
			body = body[3:]
		}
		res, err := saveText(ctx, c, conn.HNS, editSave{Cont: x.Cont, Path: x.Name, ETag: x.ETag, Text: string(body), BOM: bom})
		switch {
		case err != nil:
			j.failOne(x.Name, err)
		case res.Conflict:
			j.skip(x.Size)
			left.add(x.Name)
		default:
			rec.record(change{Cont: x.Cont, Name: x.Name, Size: res.Size, ETag: res.ETag, Version: res.Version})
			j.add(1, res.Size)
		}
		d := path0(x.Name)
		a.applyChange(context.Background(), treeChange{shallow: []opItem{{Cont: x.Cont, Path: d, Kind: "folder"}}})
	}
	return nil
}

func path0(name string) string {
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		return name[:i]
	}
	return ""
}

// softKeptSnapshot finds the soft-deleted snapshot Azure made of a file when an
// edit overwrote it (soft delete on, no versioning), and restores the soft-deleted
// snapshots so they can be read.
func softKeptSnapshot(ctx context.Context, c *blobClient, x change) (string, error) {
	if err := c.undeleteBlob(ctx, x.Cont, x.Name); err != nil {
		return "", err
	}
	vs, err := c.versions(ctx, x.Cont, x.Name)
	if err != nil {
		return "", err
	}
	best := ""
	for _, v := range vs {
		if v.Snapshot != "" && v.Snapshot > best {
			if t, err := time.Parse(time.RFC3339Nano, v.Snapshot); err == nil && t.After(x.When.Add(time.Minute)) {
				continue // made after the edit
			}
			best = v.Snapshot
		}
	}
	if best == "" {
		return "", errors.New("the earlier text isn't in soft delete any more")
	}
	return best, nil
}

// undoLifecycle puts the account's lifecycle policy back, if nobody changed it since.
func (a *app) undoLifecycle(ctx context.Context, j *job, conn *connection, changes []change, rec *actionRec) error {
	arm := a.armOf(conn)
	if arm == nil || conn.Info == nil {
		return errors.New("putting a lifecycle policy back needs a Microsoft Entra ID sign-in")
	}
	for _, x := range changes {
		if x.Kind != "policy" {
			continue
		}
		cur, existed, err := arm.lifecyclePolicyState(ctx, conn.Info.ID)
		if err != nil {
			return err
		}
		if existed && !samePolicy(cur, x.After) {
			return errors.New("the lifecycle policy changed after this: put back nothing, to keep those changes")
		}
		if x.NoPolicy {
			err = arm.deleteLifecycle(ctx, conn.Info.ID)
		} else {
			err = arm.putLifecycle(ctx, conn.Info.ID, x.Policy)
		}
		if err != nil {
			return err
		}
		rec.record(change{Cont: conn.Account, Kind: "policy", Policy: cur, After: x.Policy, NoPolicy: !existed})
		j.add(1, 0)
	}
	return nil
}

// samePolicy compares two policies as JSON values.
func samePolicy(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	xb, _ := json.Marshal(x)
	yb, _ := json.Marshal(y)
	return string(xb) == string(yb)
}

// ---------- what a change did, as Azure Monitor sees it ----------

// baseline is an account's size by tier and its list price just before a change
// that saves money (tier changes, deletes, lifecycle rules), to show later what
// the change did. Azure Monitor publishes about daily, and lifecycle rules act
// within a day or two, so the difference shows up over the following days.
type baseline struct {
	At       string        `json:"at"` // Azure Monitor's data time
	Bytes    int64         `json:"bytes"`
	Tiers    [nTiers]int64 `json:"tiers"`
	Monthly  float64       `json:"monthly"`
	Currency string        `json:"currency"`
}

// baselineOf reads the account's figures now: from the cache when Azure
// Monitor was asked within the hour. Nil without a Microsoft Entra sign-in.
func (a *app) baselineOf(conn *connection) *baseline {
	if conn == nil || conn.Info == nil {
		return nil
	}
	b, _ := a.measureNow(conn.Info, false)
	return b
}

// measureNow is an account's size by tier and list price as Azure Monitor has
// them; fresh asks again rather than using the hour-long cache.
func (a *app) measureNow(info *accountInfo, fresh bool) (*baseline, error) {
	arm := a.armFor(info.ID, info.Tenant)
	if arm == nil {
		return nil, errors.New("needs a Microsoft Entra ID sign-in")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	data, err := a.monitorCache().get("capacity|"+info.ID, monitorTTL, fresh, func() (any, error) { return arm.capacity(ctx, info.ID) })
	if err != nil {
		return nil, err
	}
	var c monitorCapacity
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, err
	}
	pt, err := fetchPrices(ctx, info.Location, info.Kind, firstNonEmpty(info.SKU, "Standard_LRS"), info.HNS, firstNonEmpty(a.cfg.settings().Currency, "USD"))
	if err != nil {
		return nil, err
	}
	return &baseline{At: c.At, Bytes: c.Bytes, Tiers: c.Tiers, Monthly: monthlyListCost(pt, &c), Currency: pt.Currency}, nil
}

// apiActionResult compares an action's account now with just before it:
// GET /api/actions/result?id=…
func (a *app) apiActionResult(w http.ResponseWriter, r *http.Request) {
	act, ok := a.actions.get(r.URL.Query().Get("id"))
	if !ok {
		fail(w, 404, errors.New("no such action"))
		return
	}
	if act.Baseline == nil || act.AccountID == "" {
		writeJSONResp(w, map[string]any{"none": true})
		return
	}
	info := a.accountByID(act.AccountID)
	if info == nil {
		writeJSONResp(w, map[string]any{"error": "the account isn't in the account list now"})
		return
	}
	now, err := a.measureNow(info, false)
	if err == nil && now.At <= act.Baseline.At { // the hour-long cache may predate a new figure
		now, err = a.measureNow(info, true)
	}
	if err != nil {
		writeJSONResp(w, map[string]any{"error": shortErr(err)})
		return
	}
	writeJSONResp(w, map[string]any{"before": act.Baseline, "now": now, "pending": now.At <= act.Baseline.At})
}
