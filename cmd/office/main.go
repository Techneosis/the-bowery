// Command office is the office host: it opens and closes an office, says
// what the office holds and what its rules say (describe, and the probe the
// resolver asks), runs the office's pull job over its inbox, and reads its
// log. It is the final judge of every placement into its office.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Techneosis/the-bowery/internal/offices"
)

var version = ""

const usage = `office: the office host. Opens and closes offices, judges placements, keeps the log.

  office ls [--json]                       the offices on this machine
  office describe <office> [--json]        what it holds, its state, its published verdicts
  office describe <office> --probe         judge the job on stdin (JSON) at the place phase
  office open <office> [--until T] [--kinds K,..] [--scope S]
  office close <office> [--until T] [--kinds K,..] [--scope S] [--now]
                                           --now also interrupts running work at once (kept, held)
  office clear <office>                    drop the owner's override: the rules decide
  office stop <office> <job>               the owner ends a running or held job (the pull job does it)
  office done <office> <job>               a job reports it has ended (from inside the office)
  office yielded <office> <job>            a held job reports it reached its safe point
  office pull <office> [--json]            one pass: running work (run phase), then the inbox
  office pull <office> --loop [--interval 1s] [--backstop 30s] [--for DUR]
                                           the pull job: long-polls the inbox, looks for events
                                           every --interval, runs a pass on either, at a retry
                                           or the run phase's interval, or at the backstop
  office log <office> [--since DUR] [--json]
                                           the activity log and the decisions log, in time order
  office record <office>                   the recorder: append decision lines (stdin); root mode
                                           runs it as the machine file's recorder, through sudo
  office check <office>                    the install checks: plugins, contracts, phases, schemas, tier,
                                           signers, peers
  office publish [--valid 10m] [--json]    publish this machine's catalog to each peer: only the
                                           offices its may_place grants, signed with the region key
  office serve [--listen HOST:PORT]        the http transport's endpoint for this machine's offices:
                                           POST /placements/<box>, POST /replies/<asker>?id=<id>,
                                           GET /catalog/<peer>; binds the machine file's listen
  office bus serve                         the region's local bus node: a unix socket under the var
                                           directory; its peer's Unix user is the seat, the region
                                           file's [bus.seats] say what that seat may publish and read;
                                           it replicates with each peer that has an address (push and
                                           pull, signed, within may_read / may_publish)
  office bus publish <topic> [--owner O,..] [--subject JSON] [--actor JSON] [--data JSON]
                     [--cause PRODUCER:SEQ] [--json]
                                           publish as your seat: the node signs and seals it;
                                           --topic T is the same as <topic>. A private.card,
                                           .request, .ticket, .hide or .note is checked against
                                           its schema first, and a shared topic may not name a
                                           private/ key
  office bus follow [--cursor C] [--topic T,..] [--once]
                                           the records your seat may read past the cursor, one JSON
                                           line each, as they arrive; exit 3 means the node let go of
                                           a reader that fell behind: resume from the cursor it names
  office bus status [--json]               the node's heads and floors, and your seat's topics
  office bus topics [--window 1h] [--schemas DIR] [--json]
                                           every topic your seat can see: its rate over the window,
                                           the last day's count, and since when it's been silent;
                                           with a catalogue, its topics never seen too
  office bus topics --catalogue --schemas DIR [--json]
                                           the catalogue: each topic's fields and an example, from
                                           DIR's <topic>.schema.json (JSON Schema for its data;
                                           OFFICE_BUS_SCHEMAS is the default DIR). Needs no node
  office doctor [--read T,..] [--publish T,..] [--schemas DIR] [--json]
                                           what this node's seat may read and publish, as whom, and
                                           each gap with the line of the region file that closes it
                                           (every catalogue topic is one to read); exit 2: gaps
  office private ls [--type T] [--json]    the private projection: every private.* record your
                                           seat reads, folded into cards, requests, tickets, hides
                                           and notes (--json: the snapshot, the shape a board draws)
  office private show <key> [--json]       one of them (private/ optional)
  office version

--until takes an RFC 3339 time or a duration from now (90m, 24h).

Root mode reads /usr/local/etc/offices and /var/lib/offices, and checks that
config and plugins are root-owned and that the pull job runs as the office's
user. OFFICE_ROOT=<dir> is dev mode: everything under <dir>, as you, and every
command says what it isn't checking. OFFICE_NOW (dev mode only) fixes the clock;
OFFICE_BUS_AS (dev mode only) names the bus seat, since the socket's peer is you.

Exit: 0 done, 1 error (doctor: 2, gaps found).`

func die(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "office: "+format+"\n", a...)
	os.Exit(1)
}

func printJSON(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		die("%v", err)
	}
	fmt.Println(string(b))
}

var layout offices.Layout

func main() {
	args := os.Args[1:]
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Println(usage)
		return
	}
	if args[0] == "version" || args[0] == "--version" {
		v := version
		if v == "" {
			v = "dev"
		}
		fmt.Printf("office %s (%s/%s)\n", v, runtime.GOOS, runtime.GOARCH)
		return
	}
	layout = offices.DetectLayout()
	if n := layout.DevNotice(); n != "" {
		fmt.Fprintln(os.Stderr, "office: "+n)
	}
	if os.Getenv("OFFICE_NOW") != "" && !layout.Dev {
		die("OFFICE_NOW is for dev mode only")
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "ls":
		cmdLs(rest)
	case "describe":
		cmdDescribe(rest)
	case "open", "close", "clear":
		cmdFlip(cmd, rest)
	case "stop", "done", "yielded":
		cmdJob(cmd, rest)
	case "record":
		cmdRecord(rest)
	case "pull":
		cmdPull(rest)
	case "log":
		cmdLog(rest)
	case "check":
		cmdCheck(rest)
	case "publish":
		cmdPublish(rest)
	case "serve":
		cmdServe(rest)
	case "bus":
		cmdBus(rest)
	case "doctor":
		cmdDoctor(rest)
	case "private":
		cmdPrivate(rest)
	default:
		die("unknown command %s (office --help)", cmd)
	}
}

// flags is a tiny parser: the office name first, then --key value pairs and
// bare --switches.
type flags struct {
	office string
	vals   map[string]string
	bools  map[string]bool
}

func parse(args []string, valued []string, switches []string) flags {
	f := flags{vals: map[string]string{}, bools: map[string]bool{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case contains(valued, a):
			if i+1 >= len(args) {
				die("%s needs a value", a)
			}
			f.vals[a] = args[i+1]
			i++
		case contains(switches, a):
			f.bools[a] = true
		case strings.HasPrefix(a, "-"):
			die("unknown option %s", a)
		case f.office == "":
			f.office = a
		default:
			die("unexpected %s", a)
		}
	}
	return f
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func need(f flags, what string) {
	if f.office == "" {
		die("%s: which office?", what)
	}
}

func now() time.Time {
	if v := os.Getenv("OFFICE_NOW"); v != "" && layout.Dev {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			die("OFFICE_NOW %q isn't RFC 3339", v)
		}
		return t
	}
	return time.Now()
}

func load(office string) *offices.Config {
	c, err := offices.Load(layout, office)
	if err != nil {
		die("%v", err)
	}
	layout.Recorder = c.L.Recorder
	return c
}

func evaluator(c *offices.Config, component string) *offices.Evaluator {
	ev := offices.NewEvaluator(c, component)
	ev.Clock = now
	return ev
}

func transport(c *offices.Config, poll time.Duration) offices.Transport {
	t, err := offices.NewTransport(c.Machine.Transport, layout, poll)
	if err != nil {
		die("%v", err)
	}
	return t
}

// ---------------------------------------------------------------- ls, describe

func catalog(c *offices.Config) *offices.Catalog {
	cat := offices.CatalogOf(c)
	st, err := offices.ReadState(layout, c.Office.Name)
	if err != nil {
		die("%v", err)
	}
	cat.State = st
	cat.Verdicts = offices.LivePublished(c, now())
	if l, err := transport(c, 0).Inbox(c.Box()).List(); err == nil {
		cat.Pending = len(l)
	}
	cat.Jobs = offices.ReadRunning(layout, c.Office.Name)
	cat.Running = len(cat.Jobs)
	return cat
}

func cmdLs(args []string) {
	f := parse(args, nil, []string{"--json"})
	if f.office != "" {
		die("ls takes no office")
	}
	ents, err := os.ReadDir(layout.Etc)
	if err != nil {
		die("%v", err)
	}
	var cats []*offices.Catalog
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(layout.OfficeFile(e.Name())); err != nil {
			continue
		}
		cats = append(cats, catalog(load(e.Name())))
	}
	if f.bools["--json"] {
		if cats == nil {
			cats = []*offices.Catalog{}
		}
		printJSON(cats)
		return
	}
	for _, c := range cats {
		fmt.Printf("%-28s %-8s %s  kinds=%s tools=%s pending=%d running=%d%s\n", c.Office, stateWord(c), c.Region,
			strings.Join(c.Kinds, ","), strings.Join(c.Holdings.Tools, ","), c.Pending, c.Running, verdictWords(c.Verdicts))
	}
}

func stateWord(c *offices.Catalog) string {
	st := c.State
	if st == nil {
		return "rules"
	}
	if st.Until != "" {
		if t, err := time.Parse(time.RFC3339, st.Until); err == nil && !now().Before(t) {
			return "rules"
		}
	}
	if len(st.Kinds) > 0 || st.Scope != "" {
		return st.State + "*"
	}
	return st.State
}

func verdictWords(vs []offices.Published) string {
	var b strings.Builder
	for _, v := range vs {
		fmt.Fprintf(&b, "  %s=%s", v.Instance, v.Verdict)
		if v.Reason != "" {
			fmt.Fprintf(&b, "(%s)", v.Reason)
		}
	}
	return b.String()
}

func cmdDescribe(args []string) {
	f := parse(args, nil, []string{"--json", "--probe"})
	need(f, "describe")
	c := load(f.office)
	if f.bools["--probe"] {
		probe(c)
		return
	}
	cat := catalog(c)
	if f.bools["--json"] {
		printJSON(cat)
		return
	}
	fmt.Printf("office   %s (region %s, machine %s, tier %s, %s mode)\n", cat.Office, cat.Region, cat.Machine, cat.Tier, cat.Mode)
	fmt.Printf("owner    %s\n", strings.Join(cat.Owner, ", "))
	fmt.Printf("kinds    %s\n", strings.Join(cat.Kinds, ", "))
	fmt.Printf("profile  %s; surfaces %s\n", cat.Profile, strings.Join(cat.Surfaces, ", "))
	fmt.Printf("holds    tools=%s secrets=%s qualifications=%s effects=%s\n", strings.Join(cat.Holdings.Tools, ","),
		strings.Join(cat.Holdings.Secrets, ","), strings.Join(cat.Holdings.Qualifications, ","), strings.Join(cat.Holdings.Effects, ","))
	for _, r := range cat.Repos {
		fmt.Printf("repo     %s modes=%s%s%s\n", r.Repo, strings.Join(r.Modes, ","), opt(" house=", r.House), opt(" scope=", r.Scope))
	}
	if cat.State == nil {
		fmt.Printf("state    no override: the rules decide (default %s)\n", cat.Default)
	} else {
		fmt.Printf("state    %s by %s at %s%s%s%s\n", cat.State.State, cat.State.By, cat.State.At, opt(" until ", cat.State.Until),
			opt(" kinds ", strings.Join(cat.State.Kinds, ",")), opt(" scope ", cat.State.Scope))
	}
	for _, v := range cat.Verdicts {
		fmt.Printf("verdict  %s %s%s until %s\n", v.Instance, v.Verdict, opt(": ", v.Reason), v.ValidUntil)
	}
	for _, r := range cat.Jobs {
		fmt.Printf("job      %s %s since %s%s%s\n", r.ID, r.State, r.Started, opt(" (", r.OnClosed+opt(": ", r.Reason)+")"),
			opt(", yielded ", r.Yielded))
	}
	fmt.Printf("inbox    %s (%d waiting)\n", cat.Box, cat.Pending)
}

func opt(prefix, v string) string {
	if v == "" {
		return ""
	}
	return prefix + v
}

// probe judges the job on stdin at the place phase, as the office itself
// would, for the resolver. Only the rules and the owner's state: the
// holdings are the resolver's to match from describe.
func probe(c *offices.Config) {
	b, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil {
		die("%v", err)
	}
	j := &offices.Job{}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(j); err != nil {
		die("the probe's job doesn't decode: %v", err)
	}
	if err := j.Validate(); err != nil {
		die("the probe's job: %v", err)
	}
	ans, err := offices.Probe(evaluator(c, "resolver-probe"), j, offices.Whoami())
	if err != nil {
		fmt.Fprintf(os.Stderr, "office: %v\n", err)
	}
	printJSON(ans)
}

// ---------------------------------------------------------------- open, close

func cmdFlip(cmd string, args []string) {
	valued := []string{"--until", "--kinds", "--scope"}
	if cmd == "clear" {
		valued = nil
	}
	f := parse(args, valued, []string{"--now"})
	need(f, cmd)
	if f.bools["--now"] && cmd != "close" {
		die("--now is close's")
	}
	c := load(f.office)
	me := offices.Whoami()
	if !layout.Dev && !contains(c.Office.Owner, me) {
		die("%s isn't an owner of %s (owners: %s)", me, c.Office.Name, strings.Join(c.Office.Owner, ", "))
	}
	if !layout.Dev && me == c.Office.User {
		die("the office's own user can't open or close it")
	}
	t := now().UTC()
	entry := offices.Entry{"event": "state", "by": me}
	// The flip records what it replaced, so the log alone says who
	// overrode whom.
	if was, err := offices.ReadState(layout, c.Office.Name); err == nil && was != nil {
		entry["was"] = was
	} else if err == nil {
		entry["was"] = "rules"
	}
	if cmd == "clear" {
		if err := offices.WriteState(layout, c.Office.Name, nil); err != nil {
			die("%v", err)
		}
		entry["state"] = "rules"
	} else {
		st := &offices.State{State: map[string]string{"open": "open", "close": "closed"}[cmd], By: me, At: t.Format(time.RFC3339)}
		if u := f.vals["--until"]; u != "" {
			if d, err := time.ParseDuration(u); err == nil {
				st.Until = t.Add(d).Format(time.RFC3339)
			} else if tt, err := time.Parse(time.RFC3339, u); err == nil {
				st.Until = tt.UTC().Format(time.RFC3339)
			} else {
				die("--until takes an RFC 3339 time or a duration (got %q)", u)
			}
		}
		if k := f.vals["--kinds"]; k != "" {
			st.Kinds = strings.Split(k, ",")
		}
		st.Scope = f.vals["--scope"]
		st.Now = f.bools["--now"]
		if err := offices.WriteState(layout, c.Office.Name, st); err != nil {
			die("%v", err)
		}
		entry["state"], entry["until"], entry["kinds"], entry["scope"] = st.State, st.Until, st.Kinds, st.Scope
		if st.Now {
			entry["now"] = true
		}
	}
	if err := offices.Append(layout, c.Office.Name, entry); err != nil {
		die("the state changed but the log can't be written: %v", err)
	}
	fmt.Printf("%s: %s\n", c.Office.Name, map[string]string{"open": "open", "close": "closed", "clear": "back to its rules"}[cmd])
}

// ---------------------------------------------------------------- running jobs

// cmdJob: the owner's stop (left as a request: the pull job, as the office,
// is what talks to the office's agents), and a job's own reports from
// inside the office, done and yielded.
func cmdJob(cmd string, args []string) {
	if len(args) != 2 || strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[1], "-") {
		die("%s <office> <job>", cmd)
	}
	f, id := parse(args[:1], nil, nil), args[1]
	c := load(f.office)
	r, err := offices.GetRunning(layout, c.Office.Name, id)
	if err != nil {
		die("%v", err)
	}
	me := offices.Whoami()
	switch cmd {
	case "stop":
		if !layout.Dev && !contains(c.Office.Owner, me) {
			die("%s isn't an owner of %s (owners: %s)", me, c.Office.Name, strings.Join(c.Office.Owner, ", "))
		}
		if err := offices.PutRequest(layout, c.Office.Name, offices.Request{Action: "stop", Job: id, By: me,
			At: offices.Stamp(now())}); err != nil {
			die("%v", err)
		}
		if err := offices.Append(layout, c.Office.Name, offices.Entry{"event": "stop-asked", "job": id, "by": me, "was": r.State}); err != nil {
			die("the stop is asked but the log can't be written: %v", err)
		}
		fmt.Printf("%s: asked to stop %s (%s); its pull job ends it on its next pass\n", c.Office.Name, id, r.State)
	case "done", "yielded":
		checkRunsAsOffice(c)
		if cmd == "done" {
			if err := offices.EndRunning(layout, c.Office.Name, id); err != nil {
				die("%v", err)
			}
			if err := offices.Append(layout, c.Office.Name, offices.Entry{"event": "done", "job": id, "was": r.State}); err != nil {
				die("%v", err)
			}
			fmt.Printf("%s: %s done\n", c.Office.Name, id)
			return
		}
		if r.State != "held" {
			die("%s isn't held (it is %s)", id, r.State)
		}
		if err := offices.UpdateRunning(layout, c.Office.Name, id, func(r *offices.Running) error {
			if r.State != "held" {
				return fmt.Errorf("%s isn't held (it is %s)", id, r.State)
			}
			r.Yielded = offices.Stamp(now())
			return nil
		}); err != nil {
			die("%v", err)
		}
		if err := offices.Append(layout, c.Office.Name, offices.Entry{"event": "yielded", "job": id, "on_closed": r.OnClosed,
			"held_at": r.HeldAt}); err != nil {
			die("%v", err)
		}
		fmt.Printf("%s: %s yielded; held until the office opens\n", c.Office.Name, id)
	}
}

// cmdRecord is the recorder: it appends decision lines (JSON, one per line,
// on stdin) to the office's decisions log, and refuses anything that isn't
// a decision. In root mode it runs only as the machine file's recorder, by
// way of sudo from the pull job and the owner's commands.
func cmdRecord(args []string) {
	f := parse(args, nil, nil)
	need(f, "record")
	c := load(f.office)
	if !layout.Dev && (c.Machine.Recorder == "" || offices.Whoami() != c.Machine.Recorder) {
		die("record runs as the machine file's recorder (%q), not %s", c.Machine.Recorder, offices.Whoami())
	}
	if !layout.Dev {
		if err := offices.RecorderCallerOK(c, os.Getenv("SUDO_USER")); err != nil {
			die("%v", err)
		}
	}
	b, err := io.ReadAll(io.LimitReader(os.Stdin, 8<<20))
	if err != nil {
		die("%v", err)
	}
	var lines [][]byte
	for _, l := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		e := offices.Entry{}
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			die("a line that isn't a JSON object: %v", err)
		}
		if _, ok := e["office"]; !ok {
			e["office"] = c.Office.Name
		}
		if _, ok := e["time"]; !ok {
			e["time"] = offices.Stamp(time.Now())
		}
		nb, _ := json.Marshal(e)
		lines = append(lines, nb)
	}
	if err := offices.RecordDecisions(layout, c.Office.Name, lines); err != nil {
		die("%v", err)
	}
}

// ---------------------------------------------------------------- pull

// checkRunsAsOffice: in root mode the pull job is the office's user and
// nobody else.
func checkRunsAsOffice(c *offices.Config) {
	if layout.Dev {
		return
	}
	u, err := user.Lookup(c.Office.User)
	if err != nil {
		die("there is no user %s on this machine: %v", c.Office.User, err)
	}
	if strconv.Itoa(os.Getuid()) != u.Uid {
		die("the pull job for %s runs as %s, not uid %d", c.Office.Name, c.Office.User, os.Getuid())
	}
}

func cmdPull(args []string) {
	f := parse(args, []string{"--interval", "--backstop", "--for"}, []string{"--json", "--loop"})
	need(f, "pull")
	c := load(f.office)
	checkRunsAsOffice(c)
	dur := func(k string, def time.Duration) time.Duration {
		v, ok := f.vals[k]
		if !ok {
			return def
		}
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			die("%s takes a duration (got %q)", k, v)
		}
		return d
	}
	interval, backstop := dur("--interval", time.Second), dur("--backstop", 30*time.Second)
	t := transport(c, interval)
	in := t.Inbox(c.Box())
	report := func(rep *offices.PullReport) {
		if f.bools["--json"] {
			printJSON(rep)
			return
		}
		for _, r := range rep.Run {
			fmt.Printf("%-8s %s%s%s\n", r.Action, r.ID, opt(" (", r.OnClosed+")"), opt(": ", r.Reason))
		}
		for _, a := range rep.Accepted {
			if a.Exit != nil {
				fmt.Printf("accepted %s, started through %s (exit %d)\n", a.ID, a.Surface, *a.Exit)
			} else {
				fmt.Printf("accepted %s, not started: %s\n", a.ID, a.Reason)
			}
		}
		for _, w := range rep.Waiting {
			fmt.Printf("waiting  %s: %s%s\n", w.ID, w.Reason, opt(", retry after ", w.RetryAfter))
		}
		for _, r := range rep.Refused {
			fmt.Printf("refused  %s: %s\n", r.ID, r.Reason)
		}
		for _, d := range rep.Dropped {
			fmt.Printf("dropped  %s: %s\n", d.ID, d.Reason)
		}
	}
	if !f.bools["--loop"] {
		rep, err := offices.Pull(c, evaluator(c, "pull"), t, in, true)
		if err != nil {
			die("%v", err)
		}
		report(rep)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if _, ok := f.vals["--for"]; ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, dur("--for", 0))
		defer cancel()
	}
	// A loop that starts again may have lost what its surfaces left running
	// (a service restart ends the whole process tree): re-attach those jobs
	// before the first pass, so none of them stays orphaned.
	if items, err := offices.Reattach(load(f.office)); err != nil {
		die("%v", err)
	} else if len(items) > 0 {
		report(&offices.PullReport{Office: c.Office.Name, Run: items})
	}
	facts := offices.NewFacts() // provider readings live as long as the loop
	for {
		c = load(f.office) // a re-installed record or machine file takes effect on the next pass
		ev := evaluator(c, "pull")
		ev.Facts = facts
		rep, err := offices.Pull(c, ev, t, in, false)
		if err != nil {
			die("%v", err)
		}
		if len(rep.Run)+len(rep.Accepted)+len(rep.Refused)+len(rep.Dropped) > 0 {
			report(rep)
		}
		// The long-poll: block on the inbox until mail lands, and meanwhile
		// look for an event (the owner's state, a config file, a gate file,
		// running work) every --interval. Wake for whichever comes first,
		// or a retry, an until or the run phase falling due, never past the
		// backstop.
		deadline := time.Now().Add(backstop)
		if due := offices.NextDue(c, rep, time.Now()); !due.IsZero() && due.Before(deadline) {
			deadline = due
		}
		// What changed while the pass was judging counts: compare against the
		// fingerprint the pass used, and pass again at once if it moved.
		events := rep.Events
		if ctx.Err() != nil {
			return
		}
		if c.Events() != events {
			continue
		}
		wctx, cancel := context.WithDeadline(ctx, deadline)
		mail := make(chan struct{})
		go func() {
			defer close(mail)
			_, _ = in.Wait(wctx, time.Until(deadline))
		}()
		tick := time.NewTicker(interval)
	wait:
		for {
			select {
			case <-mail:
				break wait
			case <-tick.C:
				if c.Events() != events {
					break wait
				}
			case <-wctx.Done():
				break wait
			}
		}
		tick.Stop()
		cancel()
		<-mail
		if ctx.Err() != nil {
			return
		}
	}
}

// ---------------------------------------------------------------- log

func cmdLog(args []string) {
	f := parse(args, []string{"--since"}, []string{"--json"})
	need(f, "log")
	c := load(f.office)
	var since time.Time
	if s := f.vals["--since"]; s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			die("--since takes a duration (got %q)", s)
		}
		since = now().Add(-d)
	}
	es, err := offices.ReadLog(layout, c.Office.Name, since)
	if err != nil {
		die("%v", err)
	}
	if f.bools["--json"] {
		for _, e := range es {
			printJSON(e)
		}
		return
	}
	for _, e := range es {
		fmt.Println(logLine(e))
	}
}

func logLine(e offices.Entry) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%v %-14v", e["time"], e["event"])
	keys := make([]string, 0, len(e))
	for k := range e {
		if k != "time" && k != "event" && k != "office" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := e[k]
		if v == nil || v == "" || v == float64(0) && k != "exit" {
			continue
		}
		switch x := v.(type) {
		case string:
			if strings.ContainsAny(x, " =") {
				fmt.Fprintf(&b, " %s=%q", k, x)
			} else {
				fmt.Fprintf(&b, " %s=%s", k, x)
			}
		default:
			j, _ := json.Marshal(x)
			fmt.Fprintf(&b, " %s=%s", k, j)
		}
	}
	return b.String()
}

// ---------------------------------------------------------------- check

// cmdCheck runs the install checks (spec §5.1, §4.2) over an office's
// record: each instance's plugin is installed, pinned, speaks its contract
// and runs at its phases, its config fits the schema, and the holdings fit
// the tier. Every problem is listed; any one fails the check.
func cmdCheck(args []string) {
	f := parse(args, nil, nil)
	need(f, "check")
	c := load(f.office)
	ev := evaluator(c, "install")
	var probs []string
	seen := map[string]bool{}
	own := ev.Instances()
	for i, in := range append(own, ev.PeerInstances()...) {
		if i < len(own) {
			if seen[in.Name] {
				probs = append(probs, fmt.Sprintf("instance %s: the name is used twice", in.Name))
			}
			seen[in.Name] = true
		} else if seen[in.Name] {
			probs = append(probs, fmt.Sprintf("peer rule %s: the name is one of the office's own instances", in.Name))
		}
		if !offices.NameRE.MatchString(in.Name) {
			probs = append(probs, fmt.Sprintf("instance %q: not a valid name", in.Name))
		}
		if in.OnClosed != "" && !contains(offices.OnClosedModes, in.OnClosed) {
			probs = append(probs, fmt.Sprintf("instance %s: on_closed %q", in.Name, in.OnClosed))
		}
		if p, ok := c.Machine.Plugins[in.Plugin]; ok && p.Kind == "state-file" {
			if len(in.Config) > 0 {
				probs = append(probs, fmt.Sprintf("instance %s: a state-file rule takes no config", in.Name))
			}
			for _, ph := range in.At {
				if !contains(offices.Phases, ph) {
					probs = append(probs, fmt.Sprintf("instance %s: there is no phase %s", in.Name, ph))
				}
			}
			continue
		}
		d, err := ev.Describe(in.Plugin)
		if err != nil {
			probs = append(probs, fmt.Sprintf("instance %s: %v", in.Name, err))
			continue
		}
		contract := in.Contract
		if contract == 0 {
			contract = 1
		}
		if contract != offices.Contract || !containsInt(d.Contracts, contract) || !containsInt(c.Machine.Plugins[in.Plugin].Contracts, contract) {
			probs = append(probs, fmt.Sprintf("instance %s: contract %d isn't spoken by the core, the plugin and its machine-file entry", in.Name, contract))
		}
		for _, ph := range in.At {
			if !contains(d.Phases, ph) {
				probs = append(probs, fmt.Sprintf("instance %s: plugin %s doesn't run at %s", in.Name, in.Plugin, ph))
			}
		}
		for _, fact := range d.Facts {
			if offices.FactSource(c.Machine, fact) == "" {
				probs = append(probs, fmt.Sprintf("instance %s: plugin %s reads fact %s, which nothing on this machine supplies", in.Name, in.Plugin, fact))
			}
		}
		if len(d.ConfigSchema) > 0 {
			var schema any
			_ = json.Unmarshal(d.ConfigSchema, &schema)
			cb, _ := json.Marshal(nz(in.Config))
			var cfg any
			_ = json.Unmarshal(cb, &cfg)
			if err := offices.ValidateSchema(schema, cfg); err != nil {
				probs = append(probs, fmt.Sprintf("instance %s: %v", in.Name, err))
			}
		}
	}
	o := c.Office
	if o.Tier != "" {
		tier, ok := c.Region.Tiers[o.Tier]
		if !ok {
			probs = append(probs, fmt.Sprintf("tier %s isn't one of the region's", o.Tier))
		} else {
			for _, e := range o.Holdings.Effects {
				if !contains(tier.Effects, e) {
					probs = append(probs, fmt.Sprintf("effect %s exceeds tier %s", e, o.Tier))
				}
			}
			if len(tier.Holds) > 0 {
				for k, has := range map[string]bool{"tools": len(o.Holdings.Tools) > 0, "repos": o.Holdings.Repos != "",
					"secrets": len(o.Holdings.Secrets) > 0, "qualifications": len(o.Holdings.Qualifications) > 0} {
					if has && !contains(tier.Holds, k) {
						probs = append(probs, fmt.Sprintf("tier %s may not hold %s", o.Tier, k))
					}
				}
			}
		}
	}
	for _, sg := range o.SignerList {
		if sg.Problem != "" {
			probs = append(probs, fmt.Sprintf("signer %s: %s, so it can never sign a placement here", strings.Join(sg.Principals, ","), sg.Problem))
		}
	}
	for name, p := range c.Region.Peers {
		if !contains(p.MayPlace, o.Name) {
			continue
		}
		if _, err := offices.ParsePublicKey(p.Key); err != nil {
			probs = append(probs, fmt.Sprintf("peer %s: its pinned key isn't usable (%v), so there is no link", name, err))
		}
		if p.Address == "" {
			probs = append(probs, fmt.Sprintf("peer %s: no address, so its askers can't be answered", name))
		} else if c.Machine.Transport == "http" {
			if _, err := offices.ParseAddress(p.Address); err != nil {
				probs = append(probs, fmt.Sprintf("peer %s: %v, so its askers can't be answered", name, err))
			}
		}
	}
	if c.Machine.Transport == "http" && c.Machine.Listen == "" {
		probs = append(probs, "the machine file's transport is http and it has no listen, so office serve has nowhere to bind")
	}
	if c.Machine.RegionKey != "" {
		k, err := offices.LoadPrivateKey(expandHome(c.Machine.RegionKey))
		pin, perr := offices.ParsePublicKey(c.Region.Key)
		switch {
		case errors.Is(err, fs.ErrPermission):
			// Not this checker's to read (the publisher's alone): fine.
		case err != nil:
			probs = append(probs, fmt.Sprintf("region_key: %v", err))
		case perr != nil || !pin.Equal(k.Public):
			probs = append(probs, fmt.Sprintf("region_key isn't region %s's key", c.Region.Region))
		}
	}
	for _, s := range o.Surfaces {
		if _, ok := c.Machine.Surfaces[s]; !ok {
			probs = append(probs, fmt.Sprintf("surface %s has no command in the machine file", s))
		}
	}
	if max := c.Region.Naming.UserMax; len(o.Name) > max || len(offices.BoxName(c.Region, o.Name)) > max {
		probs = append(probs, fmt.Sprintf("the name or its box is longer than user_max %d", max))
	}
	if len(probs) > 0 {
		for _, p := range probs {
			fmt.Fprintln(os.Stderr, "office: "+p)
		}
		die("%s: %d problem(s); the record would be refused", o.Name, len(probs))
	}
	fmt.Printf("%s: ok (%d rule instances, box %s at %s)\n", o.Name, len(ev.Instances()), c.Box(), filepath.Clean(layout.BoxDir(c.Box())))
}

func nz(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

func containsInt(xs []int, x int) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- serve

// cmdServe runs the http transport's endpoint for this machine (spec §10):
// placements and replies are stored in the on-disk boxes, where the pull
// job's directory watch wakes it at once, and catalogs `office publish`
// kept are served to the peers they were published for. It checks shape,
// never identity: the office judges everything it stores.
func cmdServe(args []string) {
	f := parse(args, []string{"--listen"}, nil)
	if f.office != "" {
		die("serve takes no office: it serves every office on this machine")
	}
	m, err := offices.LoadMachine(layout)
	if err != nil {
		die("%v", err)
	}
	if _, err := offices.LoadRegion(layout); err != nil {
		die("%v", err)
	}
	if here := offices.ThisMachine(); m.Machine != here {
		die("%s says machine %q, and this is %q", layout.MachineFile(), m.Machine, here)
	}
	if !layout.Dev && os.Geteuid() == 0 {
		die("serve doesn't run as root: give it its own user, with write access to the boxes (the install doc)")
	}
	addr := m.Listen
	if v, ok := f.vals["--listen"]; ok {
		addr = v
	}
	if addr == "" {
		die("no address to listen on: set listen in %s, or pass --listen HOST:PORT", layout.MachineFile())
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		die("%v", err)
	}
	srv := offices.NewHTTPServer(addr, &offices.Server{L: layout, Log: func(format string, a ...any) {
		fmt.Fprintf(os.Stderr, "office serve: "+format+"\n", a...)
	}})
	// The bound address, for a caller that asked for port 0.
	fmt.Printf("listening on http://%s\n", ln.Addr())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		die("%v", err)
	}
}

// ---------------------------------------------------------------- publish

// cmdPublish is catalog exchange (spec §6): for each peer the region file
// declares, this machine's offices that peer may place into, with their
// holdings, state and office-wide verdicts, signed with the region's key
// and delivered through the transport to the peer's address. A peer with
// nothing granted gets an empty catalog, so narrowing reaches it on the
// next publish. A peer no longer declared gets nothing.
func cmdPublish(args []string) {
	f := parse(args, []string{"--valid"}, []string{"--json"})
	if f.office != "" {
		die("publish takes no office: it publishes every office on this machine a peer may use")
	}
	valid := 10 * time.Minute
	if v, ok := f.vals["--valid"]; ok {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			die("--valid takes a duration (got %q)", v)
		}
		valid = d
	}
	reg, err := offices.LoadRegion(layout)
	if err != nil {
		die("%v", err)
	}
	m, err := offices.LoadMachine(layout)
	if err != nil {
		die("%v", err)
	}
	if here := offices.ThisMachine(); m.Machine != here {
		die("%s says machine %q, and this is %q", layout.MachineFile(), m.Machine, here)
	}
	if m.RegionKey == "" {
		die("%s has no region_key: publishing a catalog needs the region's private key on this machine", layout.MachineFile())
	}
	key, err := offices.LoadPrivateKey(expandHome(m.RegionKey))
	if err != nil {
		die("the region key: %v", err)
	}
	pin, err := offices.ParsePublicKey(reg.Key)
	if err != nil || !pin.Equal(key.Public) {
		die("region_key (%s) isn't region %s's key, as its region file says it", key.Public.Fingerprint(), reg.Region)
	}
	var all []*offices.Catalog
	ents, err := os.ReadDir(layout.Etc)
	if err != nil {
		die("%v", err)
	}
	for _, e := range ents {
		if e.IsDir() {
			if _, err := os.Stat(layout.OfficeFile(e.Name())); err == nil {
				all = append(all, catalog(load(e.Name())))
			}
		}
	}
	t, err := offices.NewTransport(m.Transport, layout, 0)
	if err != nil {
		die("%v", err)
	}
	peers := make([]string, 0, len(reg.Peers))
	for n := range reg.Peers {
		peers = append(peers, n)
	}
	sort.Strings(peers)
	type sent struct {
		Peer    string   `json:"peer"`
		Offices []string `json:"offices"`
		Error   string   `json:"error,omitempty"`
	}
	report := []sent{}
	now := now().UTC() // OFFICE_NOW in dev mode: a skewed publisher, for the tests
	failed := false
	for _, n := range peers {
		p := reg.Peers[n]
		doc := &offices.CatalogDoc{Region: reg.Region, Machine: m.Machine, For: n, PublishedAt: offices.Stamp(now),
			ValidUntil: offices.Stamp(now.Add(valid)), Offices: []*offices.Catalog{},
			Vocab: offices.Vocab{Priorities: nonNilS(reg.Priorities), ReservedEffects: nonNilS(reg.ReservedEffects),
				MaxExpires: reg.MaxExpires, Timezone: reg.Timezone}}
		names := []string{}
		for _, c := range all {
			if contains(p.MayPlace, c.Office) {
				doc.Offices = append(doc.Offices, c.ForPeer())
				names = append(names, c.Office)
			}
		}
		r := sent{Peer: n, Offices: names}
		body, err := offices.SignCatalog(doc, key)
		if err == nil && p.Address == "" {
			// "" is this region's own to the transport.
			err = fmt.Errorf("peer %s has no address, so there is nowhere to publish to", n)
		}
		if err == nil {
			err = t.Publish(n, p.Address, reg.Region, m.Machine, body)
		}
		if err != nil {
			r.Error, failed = err.Error(), true
		}
		report = append(report, r)
	}
	if f.bools["--json"] {
		printJSON(report)
	} else {
		for _, r := range report {
			if r.Error != "" {
				fmt.Printf("%-16s not published: %s\n", r.Peer, r.Error)
			} else {
				fmt.Printf("%-16s %d office(s)%s\n", r.Peer, len(r.Offices), opt(": ", strings.Join(r.Offices, ", ")))
			}
		}
	}
	if failed {
		os.Exit(1)
	}
}

func nonNilS(xs []string) []string {
	if xs == nil {
		return []string{}
	}
	return xs
}

// expandHome reads a leading ~/ as the invoking user's home.
func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}
