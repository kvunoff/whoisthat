package tunmode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	appconfig "whoisthat-core/lib/AppConfig"
	"whoisthat-core/lib/logger"
)

// bypassUpComment / bypassDownComment mark the accounting rules. The reader
// sums their byte counters; rules without these comments are ignored, so the
// NEW-flow tagging rule (which only sees the first packet) is never counted.
const (
	bypassUpComment   = "wt-bypass-up"
	bypassDownComment = "wt-bypass-down"
	bypassMarkBit     = "0x4"
)

const (
	firewallStdoutLimit = 8 << 20
	firewallStderrLimit = 64 << 10
)

type firewallCommand struct {
	name string
	args []string
	nft  bool
}

// firewallPlan is the pure matrix from split mode/backend to read commands.
// Each nft table is read separately: a batch of mixed-family tables via
// `nft -j -f -` fails on the supported nft versions.
func firewallPlan(mode string, backend firewallBackend) []firewallCommand {
	if mode == "include" {
		return nil
	}
	var plan []firewallCommand
	if backend == firewallNftables {
		plan = append(plan,
			firewallCommand{name: "nft", args: []string{"-j", "list", "table", "ip", "whoisthat_mangle"}, nft: true},
			firewallCommand{name: "nft", args: []string{"-j", "list", "table", "ip6", "whoisthat_mangle"}, nft: true},
		)
	} else {
		for _, bin := range []string{"iptables", "ip6tables"} {
			for _, chain := range []string{"PREROUTING", "OUTPUT"} {
				plan = append(plan, firewallCommand{
					name: bin,
					args: []string{"-t", "mangle", "-L", chain, "-n", "-v", "-x"},
				})
			}
		}
	}
	// Split rules are always nftables, even on the iptables conntrack backend.
	if mode == "exclude" {
		plan = append(plan, firewallCommand{
			name: "nft",
			args: []string{"-j", "list", "table", "inet", "whoisthat_split"},
			nft:  true,
		})
	}
	return plan
}

// runFirewallCommand is a seam for tests: production executes privileged
// binaries with ambient capabilities, while unit tests inject a fake executor
// without needing root.
var runFirewallCommand = runCommandWithCapsOutput

// runCommandWithCapsOutput mirrors runCommandWithCaps but keeps stdout clean:
// nft -j output must not be mixed with stderr from a diagnostic.
func runCommandWithCapsOutput(ctx context.Context, name string, args ...string) (string, error) {
	resolved, err := resolvePrivileged(name)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, resolved, args...)
	cmd.Env = []string{"PATH=" + scriptPath(), "LC_ALL=C"}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		AmbientCaps: []uintptr{unix.CAP_NET_ADMIN, unix.CAP_NET_RAW},
	}
	cmd.WaitDelay = 2 * time.Second
	var stdout cappedBuffer
	stdout.limit = firewallStdoutLimit
	var stderr cappedBuffer
	stderr.limit = firewallStderrLimit
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.buf.String()); msg != "" {
			return "", fmt.Errorf("%s: %w: %s", name, err, msg)
		}
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return stdout.buf.String(), nil
}

// cappedBuffer accepts at most limit bytes and discards the rest, so a
// pathological ruleset cannot make the poll allocate without bound.
type cappedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	room := b.limit - b.buf.Len()
	if room <= 0 {
		return n, nil
	}
	if len(p) > room {
		p = p[:room]
	}
	_, _ = b.buf.Write(p)
	return n, nil
}

var (
	bypassLogMu   sync.Mutex
	bypassLastLog time.Time
)

func logBypassError(err error) {
	bypassLogMu.Lock()
	defer bypassLogMu.Unlock()
	now := time.Now()
	if now.Sub(bypassLastLog) < 5*time.Second {
		return
	}
	bypassLastLog = now
	logger.Warn("bypass: cannot read firewall counters:", err)
}

// BypassCounters returns cumulative L3 bytes that left through the physical
// gateway without Xray. ok=false means no accounting rules are installed
// (proxy mode, include mode) or a required table could not be inspected; the
// caller then marks the traffic sample as partial instead of claiming full
// coverage.
func BypassCounters(ctx context.Context) (up, down int64, ok bool, err error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, false, err
	}
	plan := firewallPlan(appconfig.GetConfig().SplitTunnel.Mode, probeFirewall())
	if len(plan) == 0 {
		return 0, 0, false, nil
	}

	found := false
	for _, command := range plan {
		if err := ctx.Err(); err != nil {
			return up, down, false, err
		}
		out, runErr := runFirewallCommand(ctx, command.name, command.args...)
		if runErr != nil {
			logBypassError(runErr)
			return up, down, false, runErr
		}
		if command.nft {
			nftUp, nftDown, nftFound, parseErr := parseNftCounters(out)
			if parseErr != nil {
				return up, down, false, parseErr
			}
			up += nftUp
			down += nftDown
			found = found || nftFound
			continue
		}
		chainUp, chainDown, chainFound := parseIptablesCounters(out)
		up += chainUp
		down += chainDown
		found = found || chainFound
	}
	return up, down, found, nil
}

type nftCounterBytes struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

type nftRule struct {
	Comment string                       `json:"comment"`
	Expr    []map[string]json.RawMessage `json:"expr"`
}

// parseNftCounters sums counters referenced by wt-bypass-* rules. Both
// anonymous counters (counter.bytes in expr) and named counter objects are
// supported; the latter carry their bytes in a separate object. The caller
// passes the JSON of exactly one table, so a named counter cannot be resolved
// against another table.
func parseNftCounters(raw string) (up, down int64, found bool, err error) {
	var payload struct {
		Nftables []map[string]json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return 0, 0, false, fmt.Errorf("parse nft json: %w", err)
	}

	named := map[string]int64{}
	for _, object := range payload.Nftables {
		value, has := object["counter"]
		if !has {
			continue
		}
		var counter nftCounterBytes
		if json.Unmarshal(value, &counter) == nil && counter.Name != "" {
			named[counter.Name] = counter.Bytes
		}
	}

	for _, object := range payload.Nftables {
		value, has := object["rule"]
		if !has {
			continue
		}
		var rule nftRule
		if json.Unmarshal(value, &rule) != nil {
			continue
		}
		var bytes int64
		for _, expression := range rule.Expr {
			counter, has := expression["counter"]
			if !has {
				continue
			}
			var anonymous nftCounterBytes
			if json.Unmarshal(counter, &anonymous) == nil {
				bytes += anonymous.Bytes
				continue
			}
			var name string
			if json.Unmarshal(counter, &name) == nil {
				bytes += named[name]
			}
		}
		switch rule.Comment {
		case bypassUpComment:
			up += bytes
			found = true
		case bypassDownComment:
			down += bytes
			found = true
		}
	}
	return up, down, found, nil
}

// parseIptablesCounters reads byte counters from iptables -L -n -v -x output.
// Only rules carrying our comments are counted.
func parseIptablesCounters(raw string) (up, down int64, found bool) {
	for _, line := range strings.Split(raw, "\n") {
		if !strings.Contains(line, "/* "+bypassUpComment+" */") &&
			!strings.Contains(line, "/* "+bypassDownComment+" */") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		bytes, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		found = true
		if strings.Contains(line, "/* "+bypassUpComment+" */") {
			up += bytes
		} else {
			down += bytes
		}
	}
	return up, down, found
}
