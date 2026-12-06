package tunmode

import (
	"context"
	"errors"
	"reflect"
	"testing"

	appconfig "whoisthat-core/lib/AppConfig"
)

const nftFixture = `{"nftables": [
  {"metainfo": {"version": "1.1.7"}},
  {"counter": {"family": "inet", "name": "bypass_down", "table": "wt", "packets": 3, "bytes": 252}},
  {"rule": {"family": "inet", "table": "wt", "chain": "output", "comment": "wt-bypass-up", "expr": [
    {"mangle": {"key": {"meta": {"key": "mark"}}, "value": 1}},
    {"counter": {"packets": 5, "bytes": 420}}
  ]}},
  {"rule": {"family": "inet", "table": "wt", "chain": "input", "comment": "wt-bypass-down", "expr": [
    {"counter": "bypass_down"}
  ]}},
  {"rule": {"family": "inet", "table": "wt", "chain": "prerouting", "comment": "wt-bypass-down", "expr": [
    {"counter": {"packets": 2, "bytes": 168}}
  ]}},
  {"rule": {"family": "inet", "table": "wt", "chain": "prerouting", "expr": [
    {"mangle": {"key": {"ct": {"key": "mark"}}, "value": 1}},
    {"counter": {"packets": 99, "bytes": 99999}}
  ]}}
]}`

func TestParseNftCounters(t *testing.T) {
	up, down, found, err := parseNftCounters(nftFixture)
	if err != nil {
		t.Fatalf("parseNftCounters: %v", err)
	}
	if !found {
		t.Fatal("expected accounting rules to be found")
	}
	if up != 420 {
		t.Errorf("up = %d, want 420", up)
	}
	// Named counter (252) + anonymous prerouting counter (168).
	if down != 420 {
		t.Errorf("down = %d, want 420", down)
	}
}

func TestParseNftCountersIgnoresOtherRules(t *testing.T) {
	up, down, found, err := parseNftCounters(`{"nftables": [
	  {"rule": {"comment": "other", "expr": [{"counter": {"packets": 1, "bytes": 1000}}]}}
	]}`)
	if err != nil {
		t.Fatalf("parseNftCounters: %v", err)
	}
	if found || up != 0 || down != 0 {
		t.Fatalf("non-accounting rules counted: (%d,%d,%v)", up, down, found)
	}
}

func TestParseIptablesCounters(t *testing.T) {
	raw := `Chain PREROUTING (policy ACCEPT 0 packets, 0 bytes)
    pkts bytes target     prot opt in     out     source               destination
       3   252 WT_BYPASS_DOWN  all  --  *      *       0.0.0.0/0            0.0.0.0/0            /* wt-bypass-down */
       2   168 MARK       all  --  *      *       0.0.0.0/0            0.0.0.0/0            /* wt-bypass-up */ MARK set 0x1
       1    84            all  --  *      *       0.0.0.0/0            0.0.0.0/0
`
	up, down, found := parseIptablesCounters(raw)
	if !found {
		t.Fatal("expected commented rules to be found")
	}
	if down != 252 || up != 168 {
		t.Errorf("up/down = %d/%d, want 168/252", up, down)
	}
}

func TestFirewallPlan(t *testing.T) {
	nftMangle := []firewallCommand{
		{name: "nft", args: []string{"-j", "list", "table", "ip", "whoisthat_mangle"}, nft: true},
		{name: "nft", args: []string{"-j", "list", "table", "ip6", "whoisthat_mangle"}, nft: true},
	}
	nftSplit := firewallCommand{name: "nft", args: []string{"-j", "list", "table", "inet", "whoisthat_split"}, nft: true}
	var iptables []firewallCommand
	for _, bin := range []string{"iptables", "ip6tables"} {
		for _, chain := range []string{"PREROUTING", "OUTPUT"} {
			iptables = append(iptables, firewallCommand{
				name: bin,
				args: []string{"-t", "mangle", "-L", chain, "-n", "-v", "-x"},
			})
		}
	}

	tests := []struct {
		name    string
		mode    string
		backend firewallBackend
		want    []firewallCommand
	}{
		{name: "include skips everything", mode: "include", backend: firewallNftables},
		{name: "off nft", mode: "off", backend: firewallNftables, want: nftMangle},
		{name: "exclude nft", mode: "exclude", backend: firewallNftables, want: append(append([]firewallCommand{}, nftMangle...), nftSplit)},
		{name: "off iptables", mode: "off", backend: firewallIptables, want: iptables},
		{name: "exclude iptables", mode: "exclude", backend: firewallIptables, want: append(append([]firewallCommand{}, iptables...), nftSplit)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := firewallPlan(tt.mode, tt.backend)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("plan = %#v, want %#v", got, tt.want)
			}
			for _, command := range got {
				for _, arg := range command.args {
					if arg == "ruleset" {
						t.Fatalf("plan must not read the whole ruleset: %#v", command)
					}
				}
			}
		})
	}
}

func useSplitMode(t *testing.T, mode string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	appconfig.LoadConfig()
	if got := appconfig.SetSplitTunnelMode(mode); got != mode {
		t.Fatalf("SetSplitTunnelMode(%q) = %q", mode, got)
	}
	t.Cleanup(func() { appconfig.SetSplitTunnelMode("off") })
}

func TestBypassCountersIncludeSkipsCommands(t *testing.T) {
	useSplitMode(t, "include")
	old := runFirewallCommand
	t.Cleanup(func() { runFirewallCommand = old })
	calls := 0
	runFirewallCommand = func(context.Context, string, ...string) (string, error) {
		calls++
		return "", nil
	}

	_, _, ok, err := BypassCounters(context.Background())
	if err != nil || ok {
		t.Fatalf("include = ok %v, err %v; want ok=false, err=nil", ok, err)
	}
	if calls != 0 {
		t.Fatalf("include ran %d firewall commands, want 0", calls)
	}
}

func TestBypassCountersStopsAfterCancel(t *testing.T) {
	useSplitMode(t, "off")
	old := runFirewallCommand
	t.Cleanup(func() { runFirewallCommand = old })

	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	runFirewallCommand = func(context.Context, string, ...string) (string, error) {
		calls++
		cancel()
		return "", nil
	}

	_, _, ok, err := BypassCounters(ctx)
	if err == nil || ok {
		t.Fatalf("cancel = ok %v, err %v; want ok=false and an error", ok, err)
	}
	if calls != 1 {
		t.Fatalf("cancel ran %d commands, want exactly 1", calls)
	}
}

func TestBypassCountersReturnsErrorOnCommandFailure(t *testing.T) {
	useSplitMode(t, "off")
	old := runFirewallCommand
	t.Cleanup(func() { runFirewallCommand = old })

	want := errors.New("nft failed")
	runFirewallCommand = func(context.Context, string, ...string) (string, error) {
		return "", want
	}

	_, _, ok, err := BypassCounters(context.Background())
	if ok || !errors.Is(err, want) {
		t.Fatalf("failure = ok %v, err %v; want ok=false and %v", ok, err, want)
	}
}
