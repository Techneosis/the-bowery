package bus

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
)

// A hub and three spokes: east and west peer only the hub, and so does
// far. Every peer may read and publish every topic, and chat.message is
// addressed by its subject's `to` (<region>:<seat>), so the topic grants
// alone would send every line everywhere.
type star struct {
	nodes map[string]*Node
	dir   string
}

const addressedBus = `
[bus.addressed]
"chat.message" = "to"
`

func newStar(t *testing.T) star {
	t.Helper()
	keys := map[string]PrivateKey{}
	for _, r := range []string{"hub", "east", "west", "far"} {
		keys[r] = key(t)
	}
	seats := map[string]Topics{"alice": {Publish: Patterns{"*"}, Read: Patterns{"*"}}}
	addressed := RulesOf(region(t, addressedBus)).Addressed
	rules := func(peers ...string) (Rules, PeerKeys) {
		r := Rules{Seats: seats, Peers: map[string]Topics{}, Addressed: addressed}
		pk := PeerKeys{}
		for _, p := range peers {
			r.Peers[p] = Topics{Publish: Patterns{"*"}, Read: Patterns{"*"}}
			pk[p] = keys[p].Public
		}
		return r, pk
	}
	s := star{nodes: map[string]*Node{}, dir: t.TempDir()}
	links := map[string][]string{"hub": {"east", "west", "far"}, "east": {"hub"}, "west": {"hub"}, "far": {"hub"}}
	for name, peers := range links {
		r, pk := rules(peers...)
		// Every node knows every region's key, so a line relayed through
		// the hub still verifies where it lands.
		all := PeerKeys{}
		for reg, k := range keys {
			all[reg] = k.Public
		}
		n, err := NewNode(NodeConfig{Dir: t.TempDir(), Region: name, Rules: r, Sign: keys[name], Seal: keys[name], Peers: pk, Keys: all})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { n.Close() })
		s.nodes[name] = n
	}
	return s
}

func (s star) peering(from, to string) Peering {
	return Peering{Peer: to, Link: nodeLink{s.nodes[to]}, StateFile: filepath.Join(s.dir, from+"-"+to+".json")}
}

// say publishes a line from one region's seat to `to`.
func (s star) say(t *testing.T, from, to, text string) {
	t.Helper()
	subj, _ := json.Marshal(map[string]string{"to": to})
	data, _ := json.Marshal(map[string]string{"text": text})
	if _, err := s.nodes[from].Publish("alice", Publication{Kind: "chat.message", Owners: []string{"alice"}, Subject: subj, Data: data}); err != nil {
		t.Fatal(err)
	}
}

// push runs one push from a node to a peer, and pull one pull the other way.
func (s star) push(t *testing.T, from, to string) {
	t.Helper()
	if _, err := s.nodes[from].PushOnce(context.Background(), s.peering(from, to)); err != nil {
		t.Fatal(err)
	}
}

func (s star) pull(t *testing.T, by, from string) {
	t.Helper()
	if _, err := s.nodes[by].PullOnce(context.Background(), s.peering(by, from), 0); err != nil {
		t.Fatal(err)
	}
}

// texts is every chat.message's text a node holds.
func (s star) texts(t *testing.T, region string) []string {
	t.Helper()
	recs, err := s.nodes[region].Log().Since(Cursor{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range recs {
		var d struct{ Text string }
		if r.Event.Kind == "chat.message" && json.Unmarshal(r.Event.Data, &d) == nil {
			out = append(out, d.Text)
		}
	}
	slices.Sort(out)
	return out
}

// spread replicates every link both ways, by push and by pull, until
// nothing more moves: what each node ends up with is all it may be given.
func (s star) spread(t *testing.T) {
	for range 3 {
		for _, spoke := range []string{"east", "west", "far"} {
			s.push(t, spoke, "hub")
			s.push(t, "hub", spoke)
			s.pull(t, spoke, "hub")
			s.pull(t, "hub", spoke)
		}
	}
}

func TestAddressedLinesReachOnlyTheirRecipient(t *testing.T) {
	s := newStar(t)
	s.say(t, "east", "hub:super", "east to hub")
	s.say(t, "west", "hub:super", "west to hub")
	s.say(t, "east", "far:titania", "east to far")
	s.say(t, "hub", "west:keeper", "hub to west")
	s.say(t, "west", "east:harbormaster", "west to east")
	s.say(t, "far", "far", "far to itself")
	// A region nobody peers: east's only way out is the hub, and the hub,
	// with three ways and none of them the recipient's, keeps it.
	s.say(t, "east", "nowhere:seat", "east to nowhere")
	s.spread(t)

	want := map[string][]string{
		"hub":  {"east to far", "east to hub", "east to nowhere", "hub to west", "west to east", "west to hub"},
		"east": {"east to far", "east to hub", "east to nowhere", "west to east"},
		"west": {"hub to west", "west to east", "west to hub"},
		"far":  {"east to far", "far to itself"},
	}
	for region, w := range want {
		slices.Sort(w)
		if got := s.texts(t, region); !slices.Equal(got, w) {
			t.Errorf("%s holds %q, want %q", region, got, w)
		}
	}
}

// Each road on its own: the hub's push and a spoke's pull both hold to the
// recipient, so neither side's way of replicating can leak a line.
func TestAddressedHoldsOnPushAndOnPull(t *testing.T) {
	for _, road := range []string{"push", "pull"} {
		t.Run(road, func(t *testing.T) {
			s := newStar(t)
			s.say(t, "east", "hub:super", "east to hub")
			s.say(t, "east", "far:titania", "east to far")
			s.push(t, "east", "hub")
			for _, spoke := range []string{"west", "far"} {
				if road == "push" {
					s.push(t, "hub", spoke)
				} else {
					s.pull(t, spoke, "hub")
				}
			}
			if got := s.texts(t, "west"); len(got) != 0 {
				t.Errorf("west was given %q", got)
			}
			if got := s.texts(t, "far"); !slices.Equal(got, []string{"east to far"}) {
				t.Errorf("far holds %q, want only its own line", got)
			}
		})
	}
}

// A line with no recipient it can read (no `to`, or not a string) has
// nowhere to be delivered, so it stays home; topics not addressed go by
// their grants as before.
func TestUnaddressedLineStaysHome(t *testing.T) {
	s := newStar(t)
	for _, subj := range []string{`{}`, `{"to":7}`, `{"to":""}`} {
		if _, err := s.nodes["east"].Publish("alice", Publication{Kind: "chat.message", Owners: []string{"alice"}, Subject: json.RawMessage(subj), Data: json.RawMessage(`{"text":"lost"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.nodes["east"].Publish("alice", pub("job.started")); err != nil {
		t.Fatal(err)
	}
	s.spread(t)
	if got := s.texts(t, "hub"); len(got) != 0 {
		t.Errorf("hub was given %q", got)
	}
	if got := kinds(t, s.nodes["west"], "east/alice"); !slices.Equal(got, []string{"job.started"}) {
		t.Errorf("west holds %q of east's, want job.started alone", got)
	}
}

func TestAddressedConfigIsChecked(t *testing.T) {
	for _, bad := range []string{
		"[bus.addressed]\n\"chat.*x\" = \"to\"\n",
		"[bus.addressed]\n\"chat.message\" = \"\"\n",
		"[bus.addressed]\n\"chat.message\" = \"to.region\"\n",
	} {
		if _, err := loadRegion(t, bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
