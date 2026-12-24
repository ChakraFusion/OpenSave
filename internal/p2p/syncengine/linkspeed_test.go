package syncengine

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLinkKind(t *testing.T) {
	cases := map[string]string{
		"192.168.178.20": "lan",
		"10.0.0.5":       "lan",
		"127.0.0.1":      "lan",
		"100.99.121.82":  "vpn",
		"203.0.113.9":    "internet",
	}
	for addr, want := range cases {
		if got := linkKind(Peer{Address: addr}); got != want {
			t.Errorf("%s: %s, want %s", addr, got, want)
		}
	}
	if got := linkKind(Peer{Address: "relay"}); got != "relay" {
		t.Errorf("relay: %s", got)
	}
}

// A measured link is kept across restarts.
func TestLinkRate_KeptAcrossRestarts(t *testing.T) {
	env := setupEngine(t)
	vpn := Peer{ID: "vpn", Address: "100.99.121.82"}
	env.engine.noteLinkRate(vpn, 200<<20, 2*time.Second)
	e2 := New(env.store, nil, env.transport)
	if e2.Link(vpn).BytesPerSec == 0 {
		t.Error("the measured link was not kept")
	}
}

func TestNoteLinkRate_IgnoresTinyTransfers(t *testing.T) {
	env := setupEngine(t)
	p := Peer{ID: "p", Address: "192.168.1.2"}
	env.engine.noteLinkRate(p, 10<<10, 2*time.Second)
	if env.engine.Link(p).BytesPerSec != 0 {
		t.Error("a transfer of a few KB was taken as the link's speed")
	}
}

type probeTransport struct {
	*fakeTransport
	fail  bool
	calls int
	// perMB is how long each MB takes; a second when unset.
	perMB time.Duration
}

func (p *probeTransport) ProbeSpeed(ctx context.Context, peer Peer, n int) (int64, time.Duration, error) {
	p.calls++
	if p.fail {
		return 0, 0, errors.New("peer returned 404")
	}
	if p.perMB > 0 {
		return int64(n), time.Duration(n>>20) * p.perMB, nil
	}
	return int64(n), time.Second, nil
}

// A speed test that fails — a peer not yet updated to answer one — is tried
// again after minutes, not hours; a measured link is not tested again soon.
func TestProbeLink_RetriesAFailureSoon(t *testing.T) {
	env := setupEngine(t)
	pt := &probeTransport{fakeTransport: env.transport, fail: true}
	env.engine.prober = pt
	p := Peer{ID: "p", Name: "P", Address: "192.168.1.9"}

	if !env.engine.ProbeLinkIfDue(context.Background(), p) {
		t.Fatal("an unmeasured link was not tested")
	}
	if env.engine.ProbeLinkIfDue(context.Background(), p) {
		t.Fatal("tested again straight after a failure")
	}
	// Eleven minutes later.
	env.engine.linkMu.Lock()
	l := env.engine.links[p.ID]
	l.ProbedMs = time.Now().Add(-11 * time.Minute).UnixMilli()
	env.engine.links[p.ID] = l
	env.engine.linkMu.Unlock()
	pt.fail = false
	if !env.engine.ProbeLinkIfDue(context.Background(), p) {
		t.Fatal("a failed test was not tried again after ten minutes")
	}
	if env.engine.Link(p).BytesPerSec == 0 {
		t.Fatal("the successful test was not recorded")
	}
	if env.engine.ProbeLinkIfDue(context.Background(), p) {
		t.Error("a freshly measured link was tested again")
	}
}

// A home network finishes the test before it has measured much: it is run
// again larger, and the result is kept — not discarded as too short, which
// left the fastest link unmeasured.
func TestProbeLink_AFastLinkIsMeasured(t *testing.T) {
	env := setupEngine(t)
	pt := &probeTransport{fakeTransport: env.transport, perMB: 20 * time.Millisecond}
	env.engine.prober = pt
	p := Peer{ID: "lan", Name: "LAN", Address: "192.168.178.20"}
	env.engine.ProbeLinkIfDue(context.Background(), p)
	if got := env.engine.Link(p).BytesPerSec; got < 20<<20 {
		t.Errorf("a 50 MB/s link measured as %.0f B/s", got)
	}
	if pt.calls != 2 {
		t.Errorf("%d test(s), want the short one and a larger one", pt.calls)
	}
}

// The speed test uses the transport the engine was made with, and never looks
// at the Transport field: it runs in the background at any moment, and tests
// replace that field on a running device to make a transfer fail. Reading it
// there was a data race that failed those tests now and then.
func TestProbeLink_LeavesTheTransportFieldAlone(t *testing.T) {
	env := setupEngine(t)
	made := &probeTransport{fakeTransport: env.transport}
	replaced := &probeTransport{fakeTransport: env.transport}
	e := New(env.engine.Store, env.engine.Snapshots, made)
	e.Transport = replaced
	if !e.ProbeLinkIfDue(context.Background(), Peer{ID: "p", Name: "P", Address: "192.168.1.9"}) {
		t.Fatal("an unmeasured link was not tested")
	}
	if made.calls == 0 || replaced.calls != 0 {
		t.Errorf("%d test(s) through the engine's own transport and %d through the replaced field, want all through its own", made.calls, replaced.calls)
	}
}
