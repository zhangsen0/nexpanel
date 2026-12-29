//go:build linux

package linux

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

func readLog(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatal(err)
	}
	return string(data)
}

func waitForLogContains(t *testing.T, path, needle string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if strings.Contains(readLog(t, path), needle) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("log %s never contained %q; log:\n%s", path, needle, readLog(t, path))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

const fakeIPScript = `#!/bin/sh
printf '%s\n' "$*" >> "$0.log"
case "$*" in
  "-j link show")
    printf '%s\n' '[{"ifname":"eth0","mtu":1500},{"ifname":"lo","mtu":65536}]'
    ;;
  "-j addr show")
    printf '%s\n' '[{"ifname":"eth0","addr_info":[{"family":"inet","local":"10.0.0.5","prefixlen":24,"scope":"global"},{"family":"inet6","local":"2001:db8::5","prefixlen":64,"scope":"global"},{"family":"inet6","local":"fe80::1","prefixlen":64,"scope":"link"}]}]'
    ;;
  "-j route show default")
    printf '%s\n' '[{"dst":"default","gateway":"10.0.0.1","dev":"eth0","metric":100}]'
    ;;
  "-j -6 route show default")
    printf '%s\n' '[]'
    ;;
  *)
    exit 0
    ;;
esac
`

func setupNetworkTest(t *testing.T, timeout time.Duration) (*Adapter, string, string, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	resolvPath := filepath.Join(root, "etc", "resolv.conf")
	if err := os.WriteFile(resolvPath, []byte("nameserver 9.9.9.9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tools := t.TempDir()
	writeTool(t, tools, "ip", fakeIPScript)
	a := New(Options{Root: root, ToolDirs: []string{tools}, NetworkRollbackTimeout: timeout})
	return a, root, tools, resolvPath
}

func TestNetworkPlanValidation(t *testing.T) {
	tools := t.TempDir()
	writeTool(t, tools, "ip", "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$0.log\"\nprintf '[]\\n'\n")
	a := New(Options{ToolDirs: []string{tools}, Root: t.TempDir()})
	ctx := context.Background()
	bad := []contract.NetworkPlan{
		{Interface: ""},
		{Interface: "eth0; rm -rf /", MTU: 1500},
		{Interface: "eth0", Addresses: []string{"not-a-cidr"}},
		{Interface: "eth0", Addresses: []string{"10.0.0.1/33"}},
		{Interface: "eth0", Gateway: "not-an-ip"},
		{Interface: "eth0", DNS: []string{"not-an-ip"}},
		{Interface: "eth0", DNS: []string{"239.1.1.1"}},
		{Interface: "eth0", MTU: 575},
		{Interface: "eth0", MTU: 9001},
		{Interface: "eth0", Comment: "bad\ncomment", MTU: 1500},
		{Interface: "eth0"}, // no changes
		{Interface: "eth0", Addresses: []string{"192.168.1.2/24"}, Gateway: "2001:db8::1"},
		{Interface: "this-name-is-too-long", MTU: 1500},
	}
	for _, plan := range bad {
		if _, e := a.NetworkApply(ctx, plan); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("plan %+v = %v, want INVALID_ARGUMENT", plan, e)
		}
	}
	if _, err := os.Stat(filepath.Join(tools, "ip.log")); !os.IsNotExist(err) {
		t.Fatalf("ip executed for invalid plans: %v", err)
	}
}

func TestNetworkApplyUnsupportedToolStates(t *testing.T) {
	ctx := context.Background()
	plan := contract.NetworkPlan{Interface: "eth0", MTU: 1500}

	missing := New(Options{ToolDirs: []string{t.TempDir()}, Root: t.TempDir()})
	if _, e := missing.NetworkApply(ctx, plan); e == nil || e.Code != errs.Unsupported || !strings.Contains(e.Message, "ip") {
		t.Fatalf("missing ip = %v", e)
	}

	toolsNoJSON := t.TempDir()
	writeTool(t, toolsNoJSON, "ip", "#!/bin/sh\necho 'Option \"-j\" is unknown' >&2\nexit 1\n")
	noJSON := New(Options{ToolDirs: []string{toolsNoJSON}, Root: t.TempDir()})
	if _, e := noJSON.NetworkApply(ctx, plan); e == nil || e.Code != errs.Unsupported || !strings.Contains(e.Message, "-j") {
		t.Fatalf("no JSON ip = %v", e)
	}

	toolsBadJSON := t.TempDir()
	writeTool(t, toolsBadJSON, "ip", "#!/bin/sh\necho 'not json'\n")
	badJSON := New(Options{ToolDirs: []string{toolsBadJSON}, Root: t.TempDir()})
	if _, e := badJSON.NetworkApply(ctx, plan); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("bad JSON ip = %v", e)
	}

	toolsNoIface := t.TempDir()
	writeTool(t, toolsNoIface, "ip", "#!/bin/sh\necho '[{\"ifname\":\"eth1\",\"mtu\":1500}]'\n")
	noIface := New(Options{ToolDirs: []string{toolsNoIface}, Root: t.TempDir()})
	if _, e := noIface.NetworkApply(ctx, plan); e == nil || e.Code != errs.NotFound {
		t.Fatalf("missing interface = %v", e)
	}
}

func TestNetworkApplyCapability(t *testing.T) {
	tools := t.TempDir()
	writeTool(t, tools, "ip", fakeIPScript)
	a := New(Options{ToolDirs: []string{tools}, Root: t.TempDir()})
	rep, e := a.Capabilities(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	if !rep.Capabilities[contract.CapNetworkApply].Supported {
		t.Fatalf("network.apply with JSON ip = %+v", rep.Capabilities[contract.CapNetworkApply])
	}

	noJSON := t.TempDir()
	writeTool(t, noJSON, "ip", "#!/bin/sh\necho 'Option \"-j\" is unknown' >&2\nexit 1\n")
	b := New(Options{ToolDirs: []string{noJSON}, Root: t.TempDir()})
	rep, e = b.Capabilities(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	c := rep.Capabilities[contract.CapNetworkApply]
	if c.Supported || !strings.Contains(c.Reason, "-j") {
		t.Fatalf("network.apply without JSON ip = %+v", c)
	}
}

func TestNetworkApplyConfirmAndRollback(t *testing.T) {
	ctx := context.Background()
	a, root, tools, _ := setupNetworkTest(t, 5*time.Second)
	logPath := filepath.Join(tools, "ip.log")
	plan := contract.NetworkPlan{
		Interface: "eth0",
		Addresses: []string{"10.0.0.10/24", "2001:db8::10/64"},
		Gateway:   "10.0.0.1",
		DNS:       []string{"1.1.1.1", "2606:4700:4700::1111"},
		MTU:       1450,
	}
	id, e := a.NetworkApply(ctx, plan)
	if e != nil {
		t.Fatalf("NetworkApply: %v", e)
	}
	if !strings.HasPrefix(id, "net-") {
		t.Fatalf("operation id = %q", id)
	}
	log := readLog(t, logPath)
	for _, want := range []string{
		"link set dev eth0 mtu 1450",
		"addr replace 10.0.0.10/24 dev eth0",
		"addr replace 2001:db8::10/64 dev eth0",
		"addr del 10.0.0.5/24 dev eth0",
		"addr del 2001:db8::5/64 dev eth0",
		"route flush default",
		"route replace default via 10.0.0.1 dev eth0",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("apply log missing %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "addr flush") {
		t.Fatalf("apply unexpectedly flushed addresses:\n%s", log)
	}
	resolv, err := os.ReadFile(filepath.Join(root, "etc", "resolv.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(resolv), "nameserver 1.1.1.1") || strings.Contains(string(resolv), "9.9.9.9") {
		t.Fatalf("resolv.conf = %q", resolv)
	}
	if e := a.NetworkConfirm(ctx, id); e != nil {
		t.Fatalf("NetworkConfirm: %v", e)
	}
	if e := a.NetworkConfirm(ctx, id); e == nil || e.Code != errs.NotFound {
		t.Fatalf("second confirm = %v", e)
	}
	if e := a.NetworkRollback(ctx, id); e == nil || e.Code != errs.NotFound {
		t.Fatalf("rollback after confirm = %v", e)
	}
	time.Sleep(20 * time.Millisecond)
	if strings.Contains(readLog(t, logPath), "addr flush") {
		t.Fatalf("confirmed transaction was rolled back:\n%s", readLog(t, logPath))
	}

	// Fresh state: rollback restores addresses, routes, MTU and resolv.conf.
	b, _, bTools, bResolv := setupNetworkTest(t, 5*time.Second)
	bLog := filepath.Join(bTools, "ip.log")
	id2, e := b.NetworkApply(ctx, plan)
	if e != nil {
		t.Fatalf("second NetworkApply: %v", e)
	}
	if e := b.NetworkRollback(ctx, id2); e != nil {
		t.Fatalf("NetworkRollback: %v", e)
	}
	log = readLog(t, bLog)
	for _, want := range []string{
		"-4 addr flush dev eth0 scope global",
		"-6 addr flush dev eth0 scope global",
		"addr replace 10.0.0.5/24 dev eth0",
		"addr replace 2001:db8::5/64 dev eth0",
		"route flush default",
		"-6 route flush default",
		"route replace default via 10.0.0.1 dev eth0 metric 100",
		"link set dev eth0 mtu 1500",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("rollback log missing %q:\n%s", want, log)
		}
	}
	restored, err := os.ReadFile(bResolv)
	if err != nil {
		t.Fatal(err)
	}
	if string(restored) != "nameserver 9.9.9.9\n" {
		t.Fatalf("restored resolv.conf = %q", restored)
	}
	if e := b.NetworkRollback(ctx, id2); e == nil || e.Code != errs.NotFound {
		t.Fatalf("second rollback = %v", e)
	}
	if e := b.NetworkConfirm(ctx, "net-unknown"); e == nil || e.Code != errs.NotFound {
		t.Fatalf("unknown confirm = %v", e)
	}
	if e := b.NetworkRollback(ctx, "net-unknown"); e == nil || e.Code != errs.NotFound {
		t.Fatalf("unknown rollback = %v", e)
	}
}

func TestNetworkTransactionAutoRollback(t *testing.T) {
	ctx := context.Background()
	a, _, tools, resolvPath := setupNetworkTest(t, 300*time.Millisecond)
	logPath := filepath.Join(tools, "ip.log")
	plan := contract.NetworkPlan{
		Interface: "eth0",
		Addresses: []string{"10.0.0.10/24"},
		DNS:       []string{"1.1.1.1"},
		MTU:       1400,
	}
	id, e := a.NetworkApply(ctx, plan)
	if e != nil {
		t.Fatalf("NetworkApply: %v", e)
	}
	waitForLogContains(t, logPath, "-4 addr flush dev eth0 scope global", 10*time.Second)
	waitForLogContains(t, logPath, "link set dev eth0 mtu 1500", 10*time.Second)
	deadline := time.Now().Add(10 * time.Second)
	for {
		data, err := os.ReadFile(resolvPath)
		if err == nil && string(data) == "nameserver 9.9.9.9\n" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("auto rollback did not restore resolv.conf: %q, %v", data, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if e := a.NetworkConfirm(ctx, id); e == nil || e.Code != errs.NotFound {
		t.Fatalf("confirm after auto rollback = %v", e)
	}
	if e := a.NetworkRollback(ctx, id); e == nil || e.Code != errs.NotFound {
		t.Fatalf("rollback after auto rollback = %v", e)
	}
}

func TestNetworkApplyFailureRestoresSnapshot(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	resolvPath := filepath.Join(root, "etc", "resolv.conf")
	if err := os.WriteFile(resolvPath, []byte("nameserver 9.9.9.9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tools := t.TempDir()
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$0.log"
case "$*" in
  "-j link show") printf '%s\n' '[{"ifname":"eth0","mtu":1500}]' ;;
  "-j addr show") printf '%s\n' '[{"ifname":"eth0","addr_info":[{"family":"inet","local":"10.0.0.5","prefixlen":24,"scope":"global"}]}]' ;;
  "-j route show default") printf '%s\n' '[{"dst":"default","gateway":"10.0.0.1","dev":"eth0","metric":100}]' ;;
  "-j -6 route show default") printf '%s\n' '[]' ;;
  "route replace default via 10.0.0.1 dev eth0") echo fail >&2; exit 7 ;;
  *) exit 0 ;;
esac
`
	writeTool(t, tools, "ip", script)
	logPath := filepath.Join(tools, "ip.log")
	a := New(Options{Root: root, ToolDirs: []string{tools}, RollbackTimeout: 5 * time.Second})
	_, e := a.NetworkApply(ctx, contract.NetworkPlan{
		Interface: "eth0",
		Addresses: []string{"10.0.0.10/24"},
		Gateway:   "10.0.0.1",
		DNS:       []string{"1.1.1.1"},
		MTU:       1400,
	})
	if e == nil || e.Code != errs.OSOperationFailed {
		t.Fatalf("apply error = %v", e)
	}
	if native, ok := e.NativeCode.(int); !ok || native != 7 {
		t.Fatalf("native code = %#v", e.NativeCode)
	}
	log := readLog(t, logPath)
	for _, want := range []string{
		"-4 addr flush dev eth0 scope global",
		"addr replace 10.0.0.5/24 dev eth0",
		"route replace default via 10.0.0.1 dev eth0 metric 100",
		"link set dev eth0 mtu 1500",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("failure rollback missing %q:\n%s", want, log)
		}
	}
	data, err := os.ReadFile(resolvPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "nameserver 9.9.9.9\n" {
		t.Fatalf("failed apply did not restore resolv.conf: %q", data)
	}
}

func TestNetworkCommandGeneration(t *testing.T) {
	snap := networkSnapshot{
		Interface: "eth0",
		MTU:       1500,
		Addresses: []string{"10.0.0.5/24", "2001:db8::5/64"},
		Routes: []networkRoute{
			{Family: 4, Gateway: "10.0.0.1", Dev: "eth0", Metric: 100},
			{Family: 6, Gateway: "2001:db8::1", Dev: "eth0"},
		},
	}
	plan := contract.NetworkPlan{
		Interface: "eth0",
		Addresses: []string{"10.0.0.10/24", "10.0.0.5/24"},
		Gateway:   "10.0.0.1",
		MTU:       1400,
	}
	gotApply := joinCommands(networkApplyCommands(plan, snap))
	wantApply := []string{
		"link set dev eth0 mtu 1400",
		"addr replace 10.0.0.10/24 dev eth0",
		"addr replace 10.0.0.5/24 dev eth0",
		"addr del 2001:db8::5/64 dev eth0",
		"route flush default",
		"route replace default via 10.0.0.1 dev eth0",
	}
	if strings.Join(gotApply, "|") != strings.Join(wantApply, "|") {
		t.Fatalf("apply commands = %q, want %q", gotApply, wantApply)
	}
	gotRestore := joinCommands(networkRestoreCommands(snap))
	wantRestore := []string{
		"-4 addr flush dev eth0 scope global",
		"-6 addr flush dev eth0 scope global",
		"addr replace 10.0.0.5/24 dev eth0",
		"addr replace 2001:db8::5/64 dev eth0",
		"route flush default",
		"-6 route flush default",
		"route replace default via 10.0.0.1 dev eth0 metric 100",
		"-6 route replace default via 2001:db8::1 dev eth0",
		"link set dev eth0 mtu 1500",
	}
	if strings.Join(gotRestore, "|") != strings.Join(wantRestore, "|") {
		t.Fatalf("restore commands = %q, want %q", gotRestore, wantRestore)
	}
}

func joinCommands(cmds [][]string) []string {
	out := make([]string, 0, len(cmds))
	for _, args := range cmds {
		out = append(out, strings.Join(args, " "))
	}
	return out
}

const fakeIptablesScript = `#!/bin/sh
printf '%s\n' "$*" >> "$0.log"
case "$*" in
  "-w -S NEXPANEL")
    printf '%s\n' '-N NEXPANEL'
    printf '%s\n' '-A NEXPANEL -p tcp --dport 22 -j ACCEPT'
    ;;
  "-w -S INPUT")
    printf '%s\n' '-P INPUT ACCEPT'
    printf '%s\n' '-A INPUT -j NEXPANEL'
    printf '%s\n' '-A INPUT -p tcp --dport 80 -j ACCEPT'
    ;;
  "-w -C INPUT -j NEXPANEL") exit 0 ;;
  "-w -D INPUT -j NEXPANEL") exit 1 ;;
  *) exit 0 ;;
esac
`

const fakeNftScript = `#!/bin/sh
printf '%s\n' "$*" >> "$0.log"
case "$*" in
  "list table inet nexpanel")
    printf '%s\n' 'table inet nexpanel {'
    printf '%s\n' '  chain input {'
    printf '%s\n' '    type filter hook input priority 0; policy accept;'
    printf '%s\n' '    tcp dport 80 accept'
    printf '%s\n' '  }'
    printf '%s\n' '}'
    ;;
  "-f "*)
    cat "$2" >> "$0.log"
    ;;
  *) exit 0 ;;
esac
`

func TestFirewallApplyValidationAndUnsupported(t *testing.T) {
	ctx := context.Background()

	missing := New(Options{ToolDirs: []string{t.TempDir()}, Root: t.TempDir()})
	if _, e := missing.FirewallApply(ctx, contract.FirewallRuleset{}); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("firewall apply without tools = %v", e)
	}

	ufwTools := t.TempDir()
	writeTool(t, ufwTools, "ufw", "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$0.log\"\nexit 0\n")
	ufw := New(Options{ToolDirs: []string{ufwTools}, Root: t.TempDir()})
	if _, e := ufw.FirewallApply(ctx, contract.FirewallRuleset{}); e == nil || e.Code != errs.Unsupported || !strings.Contains(e.Message, "nftables and iptables") {
		t.Fatalf("ufw-only firewall apply = %v", e)
	}
	if _, err := os.Stat(filepath.Join(ufwTools, "ufw.log")); !os.IsNotExist(err) {
		t.Fatalf("ufw executed for unsupported firewall apply: %v", err)
	}
	rep, e := ufw.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if rep.Capabilities[contract.CapFirewallApply].Supported || rep.Capabilities[contract.CapFirewallApply].Reason == "" {
		t.Fatalf("firewall.apply with ufw only = %+v", rep.Capabilities[contract.CapFirewallApply])
	}
	if !rep.Capabilities[contract.CapFirewallStatus].Supported {
		t.Fatalf("firewall.status with ufw = %+v", rep.Capabilities[contract.CapFirewallStatus])
	}

	tools := t.TempDir()
	writeTool(t, tools, "iptables", "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$0.log\"\nexit 0\n")
	a := New(Options{ToolDirs: []string{tools}, Root: t.TempDir()})
	rep, e = a.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if !rep.Capabilities[contract.CapFirewallApply].Supported {
		t.Fatalf("firewall.apply with iptables = %+v", rep.Capabilities[contract.CapFirewallApply])
	}
	badRules := []contract.FirewallRuleset{
		{Rules: []contract.FirewallRule{{Action: "ACCEPT; rm -rf /", Protocol: "tcp"}}},
		{Rules: []contract.FirewallRule{{Action: "accept", Protocol: "tcp;rm"}}},
		{Rules: []contract.FirewallRule{{Action: "accept", Protocol: "tcp", Port: "0"}}},
		{Rules: []contract.FirewallRule{{Action: "accept", Protocol: "tcp", Port: "70000"}}},
		{Rules: []contract.FirewallRule{{Action: "accept", Protocol: "tcp", Port: "100:50"}}},
		{Rules: []contract.FirewallRule{{Action: "accept", Protocol: "tcp", Port: "22-abc"}}},
		{Rules: []contract.FirewallRule{{Action: "accept", Protocol: "icmp", Port: "22"}}},
		{Rules: []contract.FirewallRule{{Action: "accept", Protocol: "tcp", Source: "not-an-ip"}}},
		{Rules: []contract.FirewallRule{{Action: "accept", Protocol: "tcp", Source: "2001:db8::/32"}}},
		{Rules: []contract.FirewallRule{{Action: "accept", Protocol: "icmpv6"}}},
		{Rules: []contract.FirewallRule{{Action: "accept", Protocol: "tcp", Comment: "bad\"quote"}}},
		{Rules: []contract.FirewallRule{{Action: "accept", Protocol: "tcp", Comment: "line\nbreak"}}},
		{Rules: []contract.FirewallRule{{Action: "accept", Protocol: "tcp", Comment: strings.Repeat("a", 129)}}},
	}
	for _, rules := range badRules {
		if _, e := a.FirewallApply(ctx, rules); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("rules %+v = %v, want INVALID_ARGUMENT", rules, e)
		}
	}
	if _, err := os.Stat(filepath.Join(tools, "iptables.log")); !os.IsNotExist(err) {
		t.Fatalf("iptables executed for invalid rules: %v", err)
	}
}

func TestFirewallIptablesTransaction(t *testing.T) {
	ctx := context.Background()
	tools := t.TempDir()
	writeTool(t, tools, "iptables", fakeIptablesScript)
	logPath := filepath.Join(tools, "iptables.log")
	a := New(Options{ToolDirs: []string{tools}, Root: t.TempDir(), RollbackTimeout: 5 * time.Second})
	rules := contract.FirewallRuleset{Rules: []contract.FirewallRule{
		{Action: "allow", Protocol: "tcp", Port: "443", Source: "10.0.0.0/8", Comment: "web tls"},
		{Action: "drop", Protocol: "udp", Port: "53"},
	}}
	id, e := a.FirewallApply(ctx, rules)
	if e != nil {
		t.Fatalf("FirewallApply: %v", e)
	}
	if !strings.HasPrefix(id, "fw-") {
		t.Fatalf("operation id = %q", id)
	}
	log := readLog(t, logPath)
	for _, want := range []string{
		"-w -S NEXPANEL",
		"-w -S INPUT",
		"-w -F NEXPANEL",
		"-w -A NEXPANEL -s 10.0.0.0/8 -p tcp --dport 443 -m comment --comment web tls -j ACCEPT",
		"-w -A NEXPANEL -p udp --dport 53 -j DROP",
		"-w -C INPUT -j NEXPANEL",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("apply log missing %q:\n%s", want, log)
		}
	}
	if e := a.FirewallConfirm(ctx, id); e != nil {
		t.Fatalf("FirewallConfirm: %v", e)
	}
	if e := a.FirewallConfirm(ctx, id); e == nil || e.Code != errs.NotFound {
		t.Fatalf("second confirm = %v", e)
	}
	if e := a.FirewallRollback(ctx, id); e == nil || e.Code != errs.NotFound {
		t.Fatalf("rollback after confirm = %v", e)
	}

	id2, e := a.FirewallApply(ctx, rules)
	if e != nil {
		t.Fatalf("second FirewallApply: %v", e)
	}
	if e := a.FirewallRollback(ctx, id2); e != nil {
		t.Fatalf("FirewallRollback: %v", e)
	}
	log = readLog(t, logPath)
	for _, want := range []string{
		"-w -D INPUT -j NEXPANEL",
		"-w -F NEXPANEL",
		"-w -X NEXPANEL",
		"-w -N NEXPANEL",
		"-w -A NEXPANEL -p tcp --dport 22 -j ACCEPT",
		"-w -I INPUT 1 -j NEXPANEL",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("rollback log missing %q:\n%s", want, log)
		}
	}
	if e := a.FirewallRollback(ctx, id2); e == nil || e.Code != errs.NotFound {
		t.Fatalf("second rollback = %v", e)
	}
	if e := a.FirewallConfirm(ctx, "fw-unknown"); e == nil || e.Code != errs.NotFound {
		t.Fatalf("unknown confirm = %v", e)
	}
	if e := a.FirewallRollback(ctx, "fw-unknown"); e == nil || e.Code != errs.NotFound {
		t.Fatalf("unknown rollback = %v", e)
	}
}

func TestFirewallIptablesCreatesManagedChain(t *testing.T) {
	ctx := context.Background()
	tools := t.TempDir()
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$0.log"
case "$*" in
  "-w -S NEXPANEL") echo 'iptables: No chain/target/match by that name.' >&2; exit 1 ;;
  "-w -S INPUT") printf '%s\n' '-P INPUT ACCEPT' ;;
  "-w -C INPUT -j NEXPANEL") exit 1 ;;
  "-w -D INPUT -j NEXPANEL") exit 1 ;;
  *) exit 0 ;;
esac
`
	writeTool(t, tools, "iptables", script)
	logPath := filepath.Join(tools, "iptables.log")
	a := New(Options{ToolDirs: []string{tools}, Root: t.TempDir(), RollbackTimeout: 5 * time.Second})
	id, e := a.FirewallApply(ctx, contract.FirewallRuleset{})
	if e != nil {
		t.Fatalf("FirewallApply: %v", e)
	}
	log := readLog(t, logPath)
	if !strings.Contains(log, "-w -N NEXPANEL") || !strings.Contains(log, "-w -I INPUT 1 -j NEXPANEL") {
		t.Fatalf("new chain apply log:\n%s", log)
	}
	if strings.Contains(log, "-w -F NEXPANEL") {
		t.Fatalf("flushed a chain that did not exist:\n%s", log)
	}
	if e := a.FirewallRollback(ctx, id); e != nil {
		t.Fatalf("FirewallRollback: %v", e)
	}
}

func TestFirewallNftTransaction(t *testing.T) {
	ctx := context.Background()
	tools := t.TempDir()
	writeTool(t, tools, "nft", fakeNftScript)
	logPath := filepath.Join(tools, "nft.log")
	a := New(Options{ToolDirs: []string{tools}, Root: t.TempDir(), RollbackTimeout: 5 * time.Second})
	rules := contract.FirewallRuleset{Rules: []contract.FirewallRule{
		{Action: "accept", Protocol: "tcp", Port: "22", Source: "2001:db8::/32", Comment: "ssh v6"},
		{Action: "reject", Protocol: "icmp"},
	}}
	id, e := a.FirewallApply(ctx, rules)
	if e != nil {
		t.Fatalf("FirewallApply: %v", e)
	}
	log := readLog(t, logPath)
	for _, want := range []string{
		"list table inet nexpanel",
		"delete table inet nexpanel",
		"-f ",
		"table inet nexpanel {",
		"type filter hook input priority 0; policy accept;",
		`ip6 saddr 2001:db8::/32 tcp dport 22 accept comment "ssh v6"`,
		"meta l4proto icmp reject",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("nft apply log missing %q:\n%s", want, log)
		}
	}
	if e := a.FirewallConfirm(ctx, id); e != nil {
		t.Fatalf("FirewallConfirm: %v", e)
	}
	if e := a.FirewallConfirm(ctx, id); e == nil || e.Code != errs.NotFound {
		t.Fatalf("second confirm = %v", e)
	}

	id2, e := a.FirewallApply(ctx, rules)
	if e != nil {
		t.Fatalf("second FirewallApply: %v", e)
	}
	if e := a.FirewallRollback(ctx, id2); e != nil {
		t.Fatalf("FirewallRollback: %v", e)
	}
	log = readLog(t, logPath)
	if !strings.Contains(log, "tcp dport 80 accept") {
		t.Fatalf("nft rollback did not restore previous table:\n%s", log)
	}
	if strings.Count(log, "delete table inet nexpanel") < 3 {
		t.Fatalf("nft rollback did not replace current table:\n%s", log)
	}
}

func TestFirewallNftTransactionTimeout(t *testing.T) {
	ctx := context.Background()
	tools := t.TempDir()
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$0.log"
case "$*" in
  "list table inet nexpanel") echo 'Error: No such file or directory' >&2; exit 1 ;;
  "-f "*) cat "$2" >> "$0.log" ;;
  *) exit 0 ;;
esac
`
	writeTool(t, tools, "nft", script)
	logPath := filepath.Join(tools, "nft.log")
	a := New(Options{ToolDirs: []string{tools}, Root: t.TempDir(), FirewallRollbackTimeout: 300 * time.Millisecond})
	id, e := a.FirewallApply(ctx, contract.FirewallRuleset{})
	if e != nil {
		t.Fatalf("FirewallApply: %v", e)
	}
	waitForLogContains(t, logPath, "delete table inet nexpanel", 10*time.Second)
	if e := a.FirewallConfirm(ctx, id); e == nil || e.Code != errs.NotFound {
		t.Fatalf("confirm after auto rollback = %v", e)
	}
}

func TestSchedulerApplyAndList(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	cronDir := filepath.Join(root, "etc", "cron.d")
	if err := os.MkdirAll(cronDir, 0o700); err != nil {
		t.Fatal(err)
	}
	a := New(Options{Root: root, ToolDirs: []string{t.TempDir()}})
	task := contract.ScheduledTask{
		ID:       "backup",
		Name:     "backup",
		Schedule: "0 2 * * *",
		Command:  "/usr/bin/backup --now",
		Enabled:  true,
	}
	if e := a.SchedulerApply(ctx, task); e != nil {
		t.Fatalf("SchedulerApply: %v", e)
	}
	dirInfo, err := os.Stat(cronDir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o755 {
		t.Fatalf("cron.d mode = %o, want 0755", dirInfo.Mode().Perm())
	}
	path := filepath.Join(cronDir, "nexpanel-backup")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("managed cron mode = %o, want 0644", info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "0 2 * * * root /usr/bin/backup --now\n") {
		t.Fatalf("managed cron content = %q", data)
	}
	tasks, e := a.SchedulerList(ctx)
	if e != nil {
		t.Fatalf("SchedulerList: %v", e)
	}
	found := false
	for _, listed := range tasks {
		if listed.ID == "backup" {
			found = true
			if listed.Schedule != "0 2 * * *" || listed.Command != "/usr/bin/backup --now" || !listed.Enabled || listed.Manager != "cron" {
				t.Fatalf("listed managed task = %+v", listed)
			}
		}
	}
	if !found {
		t.Fatalf("managed task missing from list: %+v", tasks)
	}

	// Macro schedules are supported and listed too.
	task.Schedule = "@daily"
	task.Command = "/usr/bin/backup --daily"
	if e := a.SchedulerApply(ctx, task); e != nil {
		t.Fatalf("macro SchedulerApply: %v", e)
	}
	data, _ = os.ReadFile(path)
	if !strings.Contains(string(data), "@daily root /usr/bin/backup --daily\n") {
		t.Fatalf("macro cron content = %q", data)
	}
	tasks, e = a.SchedulerList(ctx)
	if e != nil {
		t.Fatal(e)
	}
	found = false
	for _, listed := range tasks {
		if listed.ID == "backup" && listed.Schedule == "@daily" {
			found = true
		}
	}
	if !found {
		t.Fatalf("@daily task missing from list: %+v", tasks)
	}

	// Invalid IDs never touch the filesystem.
	for _, id := range []string{"", "../escape", "bad/id", "x;y", "bad id", strings.Repeat("a", 65)} {
		bad := task
		bad.ID = id
		if e := a.SchedulerApply(ctx, bad); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("id %q = %v", id, e)
		}
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("file changed by invalid id: %v", err)
	}
	// Invalid schedules and commands are rejected and leave the file intact.
	badSchedules := []string{"", "bad", "* * * *", "* * * * * *", "60 * * * *", "0 24 * * *", "0 0 0 * *", "0 0 * 13 *", "0 0 * * 8", "0 0 * * ;", "@notamacro"}
	for _, schedule := range badSchedules {
		bad := task
		bad.Schedule = schedule
		if e := a.SchedulerApply(ctx, bad); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("schedule %q = %v", schedule, e)
		}
	}
	badCommands := []string{"echo ok\nrm -rf /", "echo ok\r", "echo \x01bad", strings.Repeat("a", maxCronCommandLength+1)}
	for _, command := range badCommands {
		bad := task
		bad.Command = command
		if e := a.SchedulerApply(ctx, bad); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("command %q = %v", command, e)
		}
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("file changed by invalid task: %v", err)
	}

	// Disabled tasks and empty commands remove the managed file.
	disabled := task
	disabled.Enabled = false
	if e := a.SchedulerApply(ctx, disabled); e != nil {
		t.Fatalf("disable task: %v", e)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("disabled task file still exists: %v", err)
	}
	if e := a.SchedulerApply(ctx, task); e != nil {
		t.Fatal(e)
	}
	emptyCommand := task
	emptyCommand.Command = "   "
	if e := a.SchedulerApply(ctx, emptyCommand); e != nil {
		t.Fatalf("empty command remove: %v", e)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("empty command file still exists: %v", err)
	}
	tasks, e = a.SchedulerList(ctx)
	if e != nil {
		t.Fatal(e)
	}
	for _, listed := range tasks {
		if listed.ID == "backup" {
			t.Fatalf("removed task still listed: %+v", listed)
		}
	}
}

func TestSchedulerApplySymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "etc")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	// The adapter sees /etc/cron.d as absent (through the escaping link) and
	// the capability is unsupported; if a cron tool exists it must still
	// refuse to create a directory through the escaping link.
	tools := t.TempDir()
	writeTool(t, tools, "crond", "#!/bin/sh\nexit 0\n")
	b := New(Options{Root: root, ToolDirs: []string{tools}})
	e := b.SchedulerApply(context.Background(), contract.ScheduledTask{
		ID: "escape", Schedule: "* * * * *", Command: "/bin/true", Enabled: true,
	})
	if e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("escaping cron dir = %v", e)
	}
	if _, err := os.Stat(filepath.Join(outside, "cron.d")); !os.IsNotExist(err) {
		t.Fatalf("created directory outside root: %v", err)
	}
}

func TestPackageInstallAllManagers(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		tool string
		want string
	}{
		{"apt", "apt-get", "install\n-y\n--no-install-recommends\nnginx\n"},
		{"dnf", "dnf", "install\n-y\nnginx\n"},
		{"yum", "yum", "install\n-y\nnginx\n"},
		{"apk", "apk", "add\n--no-cache\nnginx\n"},
		{"pacman", "pacman", "-S\n--noconfirm\nnginx\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tools := t.TempDir()
			writeTool(t, tools, tc.tool, "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$0.args\"\n")
			a := New(Options{ToolDirs: []string{tools}, AllowPackageInstall: true, Root: t.TempDir()})
			rep, e := a.Capabilities(ctx)
			if e != nil {
				t.Fatal(e)
			}
			if !rep.Capabilities[contract.CapPackageInstall].Supported {
				t.Fatalf("package.install = %+v", rep.Capabilities[contract.CapPackageInstall])
			}
			if !rep.Capabilities["package."+tc.name].Supported {
				t.Fatalf("package.%s = %+v", tc.name, rep.Capabilities["package."+tc.name])
			}
			op, e := a.PackageInstall(ctx, "nginx")
			if e != nil || op == "" {
				t.Fatalf("PackageInstall = %q, %v", op, e)
			}
			args, err := os.ReadFile(filepath.Join(tools, tc.tool+".args"))
			if err != nil {
				t.Fatal(err)
			}
			if string(args) != tc.want {
				t.Fatalf("%s argv = %q, want %q", tc.tool, args, tc.want)
			}
		})
	}
}

func TestPackageInstallGateAndFailures(t *testing.T) {
	ctx := context.Background()

	// Gate off: even a supported manager must not run.
	tools := t.TempDir()
	writeTool(t, tools, "dnf", "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$0.log\"\n")
	disabled := New(Options{ToolDirs: []string{tools}, Root: t.TempDir()})
	if _, e := disabled.PackageInstall(ctx, "nginx"); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("disabled dnf install = %v", e)
	}
	if _, err := os.Stat(filepath.Join(tools, "dnf.log")); !os.IsNotExist(err) {
		t.Fatalf("dnf ran while disabled: %v", err)
	}
	rep, e := disabled.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if rep.Capabilities[contract.CapPackageInstall].Supported || !strings.Contains(rep.Capabilities[contract.CapPackageInstall].Reason, "disabled") {
		t.Fatalf("disabled package.install = %+v", rep.Capabilities[contract.CapPackageInstall])
	}

	// Allow true but no supported manager.
	noManagers := New(Options{ToolDirs: []string{t.TempDir()}, AllowPackageInstall: true, Root: t.TempDir()})
	if _, e := noManagers.PackageInstall(ctx, "nginx"); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("install without managers = %v", e)
	}
	rep, e = noManagers.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if rep.Capabilities[contract.CapPackageInstall].Supported || rep.Capabilities[contract.CapPackageInstall].Reason == "" {
		t.Fatalf("package.install without managers = %+v", rep.Capabilities[contract.CapPackageInstall])
	}

	// Invalid names never invoke the tool.
	validTools := t.TempDir()
	writeTool(t, validTools, "dnf", "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$0.log\"\n")
	a := New(Options{ToolDirs: []string{validTools}, AllowPackageInstall: true, Root: t.TempDir()})
	for _, name := range []string{"", "-y", "nginx; id", "bad name", "a/b", "x\ny"} {
		if _, e := a.PackageInstall(ctx, name); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("package name %q = %v", name, e)
		}
	}
	if _, err := os.Stat(filepath.Join(validTools, "dnf.log")); !os.IsNotExist(err) {
		t.Fatalf("dnf ran for invalid name: %v", err)
	}

	// A failing manager returns the structured error with the exit code.
	failTools := t.TempDir()
	writeTool(t, failTools, "dnf", "#!/bin/sh\nexit 5\n")
	failing := New(Options{ToolDirs: []string{failTools}, AllowPackageInstall: true, Root: t.TempDir()})
	if _, e := failing.PackageInstall(ctx, "nginx"); e == nil || e.Code != errs.OSOperationFailed {
		t.Fatalf("failing install = %v", e)
	} else if v, ok := e.NativeCode.(int); !ok || v != 5 {
		t.Fatalf("native code = %#v", e.NativeCode)
	}
}
