package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Techneosis/the-bowery/internal/offices"
	"github.com/Techneosis/the-bowery/pkg/bus"
)

// ---------------------------------------------------------------- doctor

// The seat a bus command speaks for: the Unix user, or OFFICE_BUS_AS in dev
// mode (the node checks the same).
func busSeat() string {
	if as := os.Getenv("OFFICE_BUS_AS"); as != "" {
		if !layout.Dev {
			die("OFFICE_BUS_AS is for dev mode only: the seat is your Unix user")
		}
		return as
	}
	return offices.Whoami()
}

// schemasDir is --schemas, or OFFICE_BUS_SCHEMAS: a directory of
// <topic>.schema.json, read by path.
func schemasDir(f flags) string {
	if v, ok := f.vals["--schemas"]; ok {
		return v
	}
	return os.Getenv("OFFICE_BUS_SCHEMAS")
}

func loadCatalogue(dir string) []bus.TopicSchema {
	if dir == "" {
		return nil
	}
	cat, err := bus.LoadSchemas(expandHome(dir))
	if err != nil {
		die("%v", err)
	}
	return cat
}

// nodeStatus asks the node for the seat's status, and says why not instead
// of dying: no node is one of the doctor's findings.
func nodeStatus() (*bus.Status, error) {
	sock := layout.BusSocket()
	c, err := net.DialTimeout("unix", sock, 5*time.Second)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	req := bus.Request{Op: "status"}
	if as := os.Getenv("OFFICE_BUS_AS"); as != "" && layout.Dev {
		req.As = as
	}
	b, _ := json.Marshal(req)
	if _, err := c.Write(append(b, '\n')); err != nil {
		return nil, err
	}
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		return nil, fmt.Errorf("it closed the connection without an answer")
	}
	var r bus.Reply
	if err := json.Unmarshal(line, &r); err != nil {
		return nil, fmt.Errorf("its answer isn't a reply: %v", err)
	}
	if r.Error != "" {
		return nil, fmt.Errorf("%s", r.Error)
	}
	if r.Status == nil {
		return nil, fmt.Errorf("its answer has no status")
	}
	return r.Status, nil
}

type doctorGap struct {
	What    string   `json:"what"`            // read, publish, node, region, machine
	Topic   string   `json:"topic,omitempty"` // for read and publish
	Problem string   `json:"problem"`
	File    string   `json:"file,omitempty"` // the file the fix goes in
	Fix     []string `json:"fix"`            // the lines, exactly; or what to run
}

type doctorNode struct {
	Socket string `json:"socket"`
	Up     bool   `json:"up"`
	Error  string `json:"error,omitempty"`
}

type doctorReport struct {
	Region  string      `json:"region"`
	Machine string      `json:"machine"`
	Seat    string      `json:"seat"`
	Read    []string    `json:"read"`
	Publish []string    `json:"publish"`
	Node    doctorNode  `json:"node"`
	Gaps    []doctorGap `json:"gaps"`
}

func tomlList(xs []string) string {
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = strconv.Quote(x)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// cmdDoctor says what this node's seat may read and publish, as whom, and
// each gap with the line that closes it. It changes nothing. Exit 2: gaps.
func cmdDoctor(args []string) {
	f := parse(args, []string{"--read", "--publish", "--schemas"}, []string{"--json"})
	if f.office != "" {
		die("doctor takes no arguments: --read T,.. --publish T,.. --schemas DIR")
	}
	wantRead, wantPub := splitList(f.vals["--read"]), splitList(f.vals["--publish"])
	for _, t := range append(append([]string{}, wantRead...), wantPub...) {
		if !offices.ValidTopicPattern(t) {
			die(`%q isn't a topic pattern ("*", "job.*" or job.started)`, t)
		}
	}
	for _, s := range loadCatalogue(schemasDir(f)) {
		if !slices.Contains(wantRead, s.Topic) {
			wantRead = append(wantRead, s.Topic)
		}
	}

	rep := doctorReport{Seat: busSeat(), Read: []string{}, Publish: []string{}, Gaps: []doctorGap{},
		Node: doctorNode{Socket: layout.BusSocket()}}
	regionFile := layout.RegionFile()
	reg, regErr := offices.LoadRegion(layout)
	if regErr != nil {
		rep.Gaps = append(rep.Gaps, doctorGap{What: "region", Problem: regErr.Error(), File: regionFile,
			Fix: []string{"office check <office> (the install checks), then fix what it names in " + regionFile}})
	}
	here := offices.ThisMachine()
	rep.Machine = here
	if m, err := offices.LoadMachine(layout); err != nil {
		rep.Gaps = append(rep.Gaps, doctorGap{What: "machine", Problem: err.Error(), File: layout.MachineFile(),
			Fix: []string{"machine = " + strconv.Quote(here)}})
	} else if m.Machine != here {
		rep.Gaps = append(rep.Gaps, doctorGap{What: "machine", File: layout.MachineFile(),
			Problem: fmt.Sprintf("%s says machine %q, and this is %q", layout.MachineFile(), m.Machine, here),
			Fix:     []string{"machine = " + strconv.Quote(here)}})
	}

	st, nodeErr := nodeStatus()
	if nodeErr != nil {
		rep.Node.Error = nodeErr.Error()
		rep.Gaps = append(rep.Gaps, doctorGap{What: "node",
			Problem: fmt.Sprintf("no bus node at %s: %v", rep.Node.Socket, nodeErr),
			Fix:     []string{"office bus serve (as the bus node's user; root mode runs it as a service)"}})
	} else {
		rep.Node.Up = true
		rep.Region = st.Region
		rep.Read, rep.Publish = st.MayRead, st.MayPublish
		if st.Seat != rep.Seat {
			rep.Gaps = append(rep.Gaps, doctorGap{What: "node",
				Problem: fmt.Sprintf("the node sees you as seat %s, not %s", st.Seat, rep.Seat),
				Fix:     []string{"run office doctor as " + rep.Seat + "'s Unix user"}})
		}
	}

	// The region file is what a fix edits, so its grants are the ones
	// checked; the node only knows the ones it was started with.
	var seat offices.BusSeat
	hasTable := false
	if reg != nil {
		rep.Region = reg.Region
		seat, hasTable = reg.Bus.Seats[rep.Seat]
		rep.Read, rep.Publish = nonNilList(seat.Read), nonNilList(seat.Publish)
		if st != nil && (!slices.Equal(st.MayRead, rep.Read) || !slices.Equal(st.MayPublish, rep.Publish)) {
			rep.Gaps = append(rep.Gaps, doctorGap{What: "node",
				Problem: fmt.Sprintf("the bus node runs older grants for %s than %s says (reads %s, publishes %s)",
					rep.Seat, regionFile, dashList(st.MayRead), dashList(st.MayPublish)),
				Fix: []string{"restart the bus node (office bus serve): it reads the region file when it starts"}})
		}
	}

	grantGaps := 0
	for _, dir := range []struct {
		key   string
		have  []string
		wants []string
	}{{"read", rep.Read, wantRead}, {"publish", rep.Publish, wantPub}} {
		var missing []string
		for _, w := range dir.wants {
			if !bus.Patterns(dir.have).Cover(w) && !slices.Contains(missing, w) {
				missing = append(missing, w)
			}
		}
		if len(missing) == 0 {
			continue
		}
		line := dir.key + " = " + tomlList(append(append([]string{}, dir.have...), missing...))
		fix := []string{line}
		if !hasTable {
			fix = []string{"[bus.seats." + rep.Seat + "]", line}
		}
		for _, w := range missing {
			p := fmt.Sprintf("%s can't %s %s", rep.Seat, dir.key, w)
			if !hasTable {
				p = fmt.Sprintf("%s has no [bus.seats.%s]: can't %s %s", rep.Seat, rep.Seat, dir.key, w)
			}
			rep.Gaps = append(rep.Gaps, doctorGap{What: dir.key, Topic: w, Problem: p, File: regionFile, Fix: fix})
			grantGaps++
		}
	}

	if f.bools["--json"] {
		printJSON(rep)
	} else {
		printDoctor(rep, grantGaps, hasTable, len(wantRead)+len(wantPub))
	}
	if len(rep.Gaps) > 0 {
		os.Exit(2)
	}
}

func nonNilList(xs []string) []string {
	if xs == nil {
		return []string{}
	}
	return xs
}

func dashList(xs []string) string {
	if len(xs) == 0 {
		return "-"
	}
	return strings.Join(xs, ", ")
}

func printDoctor(rep doctorReport, grantGaps int, hasTable bool, wanted int) {
	node := rep.Node.Socket + ": up"
	if !rep.Node.Up {
		node = rep.Node.Socket + ": down"
	}
	for _, l := range [][2]string{
		{"region", dashList([]string{rep.Region})}, {"machine", rep.Machine}, {"seat", rep.Seat},
		{"reads", dashList(rep.Read)}, {"publishes", dashList(rep.Publish)}, {"bus node", node},
	} {
		fmt.Printf("%-10s%s\n", l[0], l[1])
	}
	fixed := map[string]bool{} // one fix line per file and key, however many topics it adds
	for _, g := range rep.Gaps {
		fmt.Printf("%-10s%s\n", "gap", g.Problem)
		key := g.File + "\x00" + strings.Join(g.Fix, "\n")
		if fixed[key] {
			continue
		}
		fixed[key] = true
		switch {
		case (g.What == "read" || g.What == "publish") && !hasTable:
			fmt.Printf("%-10sadd to %s:\n", "fix", g.File)
			for _, l := range g.Fix {
				fmt.Printf("%-10s  %s\n", "", l)
			}
		case g.What == "read" || g.What == "publish":
			fmt.Printf("%-10s%s, [bus.seats.%s]: %s\n", "fix", g.File, rep.Seat, g.Fix[0])
		case g.File != "" && g.What == "machine":
			fmt.Printf("%-10s%s: %s\n", "fix", g.File, g.Fix[0])
		default:
			fmt.Printf("%-10s%s\n", "fix", g.Fix[0])
		}
	}
	switch {
	case grantGaps > 0:
		fmt.Printf("%-10srestart the bus node (office bus serve) so it reads the new grants\n", "then")
	case len(rep.Gaps) == 0 && wanted == 0:
		fmt.Println("no gaps (name what you need with --read and --publish, or a catalogue with --schemas)")
	case len(rep.Gaps) == 0:
		fmt.Println("no gaps")
	}
}

// ---------------------------------------------------------------- bus topics

type topicRow struct {
	Topic  string  `json:"topic"`
	Rate   float64 `json:"rate_per_hour"` // over the window
	Day    int     `json:"last_day"`
	Last   string  `json:"last,omitempty"` // the last event's at, as the record has it
	State  string  `json:"state"`          // live, silent, never, unreadable
	Schema bool    `json:"schema"`         // in the catalogue
}

// busTopics lists every topic the seat can see: each one it has a record
// of, each one its read grants name exactly, and each one the catalogue
// has; with the rate over --window, the last day's count, and since when it
// has been silent. --catalogue prints the schemas' fields and examples
// instead, and needs no node.
func busTopics(args []string) {
	f := parse(args, []string{"--schemas", "--window"}, []string{"--catalogue", "--json"})
	if f.office != "" {
		die("bus topics takes no arguments: --schemas DIR --window 1h --catalogue --json")
	}
	cat := loadCatalogue(schemasDir(f))
	if f.bools["--catalogue"] {
		if schemasDir(f) == "" {
			die("bus topics --catalogue: which schemas? --schemas DIR or OFFICE_BUS_SCHEMAS (one <topic>.schema.json each)")
		}
		printCatalogue(cat, f.bools["--json"])
		return
	}
	window := time.Hour
	if v, ok := f.vals["--window"]; ok {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			die("--window takes a duration like 1h, not %q", v)
		}
		window = d
	}

	r, ok := busReply(busRequest(bus.Request{Op: "status"}))
	switch {
	case !ok:
		die("the bus node closed the connection without an answer")
	case r.Error != "":
		die("%s", r.Error)
	case r.Status == nil:
		die("the bus node's answer has no status")
	}
	mayRead := bus.Patterns(r.Status.MayRead)

	at := now().UTC()
	rows := map[string]*topicRow{}
	lasts := map[string]time.Time{}
	row := func(t string) *topicRow {
		if rows[t] == nil {
			rows[t] = &topicRow{Topic: t}
		}
		return rows[t]
	}
	rd := busRequest(bus.Request{Op: "follow", Once: true})
	for {
		rep, ok := busReply(rd)
		if !ok {
			die("the bus node closed the connection before it caught up")
		}
		if rep.Error != "" {
			die("%s", rep.Error)
		}
		if rep.CaughtUp || rep.End != "" {
			break
		}
		if rep.Record == nil {
			continue
		}
		var rec struct {
			Event struct {
				Kind string `json:"kind"`
				At   string `json:"at"`
			} `json:"event"`
		}
		if err := json.Unmarshal(*rep.Record, &rec); err != nil {
			continue
		}
		when, err := time.Parse(time.RFC3339Nano, rec.Event.At)
		if err != nil {
			continue
		}
		tr := row(rec.Event.Kind)
		if !when.After(at) && at.Sub(when) < window {
			tr.Rate++
		}
		if !when.After(at) && at.Sub(when) < 24*time.Hour {
			tr.Day++
		}
		if when.After(lasts[tr.Topic]) {
			lasts[tr.Topic], tr.Last = when, rec.Event.At
		}
	}
	for _, g := range mayRead {
		if offices.ValidTopic(g) {
			row(g)
		}
	}
	for _, s := range cat {
		row(s.Topic).Schema = true
	}

	out := make([]topicRow, 0, len(rows))
	for _, tr := range rows {
		tr.Rate = math.Round(tr.Rate/window.Hours()*10) / 10
		switch {
		case tr.Last == "" && !mayRead.Match(tr.Topic):
			tr.State = "unreadable"
		case tr.Last == "":
			tr.State = "never"
		case at.Sub(lasts[tr.Topic]) < window:
			tr.State = "live"
		default:
			tr.State = "silent"
		}
		out = append(out, *tr)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Topic < out[j].Topic })
	if f.bools["--json"] {
		printJSON(out)
		return
	}
	w := len("TOPIC")
	for _, tr := range out {
		w = max(w, len(tr.Topic))
	}
	fmt.Printf("%-*s  %8s  %6s  %s\n", w, "TOPIC", "RATE", "24H", "STATE (over the last "+shortDur(window)+")")
	for _, tr := range out {
		state := map[string]string{
			"live":       "live, last " + tr.Last,
			"silent":     "silent since " + tr.Last + " (" + shortDur(at.Sub(lasts[tr.Topic])) + " ago)",
			"never":      "never seen",
			"unreadable": "not yours to read (office doctor)",
		}[tr.State]
		fmt.Printf("%-*s  %8s  %6d  %s\n", w, tr.Topic, strconv.FormatFloat(tr.Rate, 'f', -1, 64)+"/h", tr.Day, state)
	}
}

func shortDur(d time.Duration) string {
	d = d.Round(time.Minute)
	s := d.String()
	s = strings.TrimSuffix(s, "0s")
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	if s == "" {
		return "0m"
	}
	return s
}

func printCatalogue(cat []bus.TopicSchema, asJSON bool) {
	if asJSON {
		if cat == nil {
			cat = []bus.TopicSchema{}
		}
		printJSON(cat)
		return
	}
	for i, s := range cat {
		if i > 0 {
			fmt.Println()
		}
		fmt.Printf("%s  %s\n", s.Topic, s.Description)
		nw, tw := 0, 0
		for _, fl := range s.Fields {
			nw, tw = max(nw, len(fl.Name)), max(tw, len(fl.Type))
		}
		tw = max(tw, len("integer"))
		for _, fl := range s.Fields {
			req := ""
			if fl.Required {
				req = "required"
			}
			desc := fl.Description
			if len(fl.Enum) > 0 {
				desc = strings.TrimSpace(desc + " (" + strings.Join(fl.Enum, ", ") + ")")
			}
			fmt.Println(strings.TrimRight(fmt.Sprintf("  %-*s  %-*s  %-8s  %s", nw, fl.Name, tw, fl.Type, req, desc), " "))
		}
		fmt.Printf("  example %s\n", s.Example)
		fmt.Printf("  schema  %s\n", s.File)
	}
}
