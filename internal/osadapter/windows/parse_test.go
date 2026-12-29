package windows

import (
	"encoding/binary"
	"net"
	"strings"
	"testing"
	"unsafe"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

func TestLayoutConstants(t *testing.T) {
	if got := int(unsafe.Sizeof(mibIPForwardRow2{})); got != ipForwardRowSize {
		t.Fatalf("MIB_IPFORWARD_ROW2 size = %d, want %d", got, ipForwardRowSize)
	}
	if got := int(unsafe.Offsetof(mibIPForwardTable2{}.Rows)); got != ipForwardTableHdr {
		t.Fatalf("MIB_IPFORWARD_TABLE2 rows offset = %d, want %d", got, ipForwardTableHdr)
	}
	if got := int(unsafe.Sizeof(mibIfRow{})); got != ifRowSize {
		t.Fatalf("MIB_IFROW size = %d, want %d", got, ifRowSize)
	}
	if got := int(unsafe.Offsetof(mibIfTable{}.Table)); got != ifTableHdr {
		t.Fatalf("MIB_IFTABLE table offset = %d, want %d", got, ifTableHdr)
	}
	if got := int(unsafe.Offsetof(mibIfRow{}.InOctets)); got != ifRowInOctets {
		t.Fatalf("MIB_IFROW inOctets offset = %d, want %d", got, ifRowInOctets)
	}
	if got := int(unsafe.Offsetof(mibIPForwardRow2{}.Metric)); got != ipForwardMetric {
		t.Fatalf("MIB_IPFORWARD_ROW2 metric offset = %d, want %d", got, ipForwardMetric)
	}
}

func putSockaddrV4(dst []byte, ip [4]byte) {
	binary.LittleEndian.PutUint16(dst[0:2], 2)
	copy(dst[4:8], ip[:])
}

func putSockaddrV6(dst []byte, ip net.IP) {
	binary.LittleEndian.PutUint16(dst[0:2], 23)
	copy(dst[8:24], ip.To16())
}

func TestParseSockaddr(t *testing.T) {
	b := make([]byte, 28)
	putSockaddrV4(b, [4]byte{192, 0, 2, 7})
	ip, ok := parseSockaddr(b[:28])
	if !ok || !ip.Equal(net.ParseIP("192.0.2.7")) || ip.To4() == nil {
		t.Fatalf("ipv4 parse = %v, %v", ip, ok)
	}
	b = make([]byte, 28)
	putSockaddrV6(b, net.ParseIP("2001:db8::5"))
	ip, ok = parseSockaddr(b)
	if !ok || !ip.Equal(net.ParseIP("2001:db8::5")) {
		t.Fatalf("ipv6 parse = %v, %v", ip, ok)
	}
	if _, ok := parseSockaddr([]byte{1, 0, 0, 0, 0, 0, 0, 0}); ok {
		t.Fatal("unknown family should fail")
	}
}

func TestParseForwardTable2(t *testing.T) {
	data := make([]byte, ipForwardTableHdr+2*ipForwardRowSize)
	binary.LittleEndian.PutUint32(data[0:4], 2)

	row0 := data[ipForwardTableHdr : ipForwardTableHdr+ipForwardRowSize]
	binary.LittleEndian.PutUint32(row0[ipForwardIndex:ipForwardIndex+4], 12)
	putSockaddrV4(row0[ipForwardDest:ipForwardDest+28], [4]byte{0, 0, 0, 0})
	row0[ipForwardPrefix] = 0
	putSockaddrV4(row0[ipForwardNextHop:ipForwardNextHop+28], [4]byte{10, 0, 0, 1})
	binary.LittleEndian.PutUint32(row0[ipForwardMetric:ipForwardMetric+4], 25)

	row1 := data[ipForwardTableHdr+ipForwardRowSize : ipForwardTableHdr+2*ipForwardRowSize]
	binary.LittleEndian.PutUint32(row1[ipForwardIndex:ipForwardIndex+4], 7)
	putSockaddrV6(row1[ipForwardDest:ipForwardDest+28], net.ParseIP("2001:db8::"))
	row1[ipForwardPrefix] = 32
	// NextHop stays zero (unspecified) -> no gateway.
	binary.LittleEndian.PutUint32(row1[ipForwardMetric:ipForwardMetric+4], 10)

	routes := parseForwardTable2(data, map[uint32]string{12: "Ethernet", 7: "Ethernet 2"})
	if len(routes) != 2 {
		t.Fatalf("routes = %+v", routes)
	}
	if routes[0].Destination != "0.0.0.0/0" || routes[0].Gateway != "10.0.0.1" ||
		routes[0].Interface != "Ethernet" || routes[0].Metric != 25 {
		t.Fatalf("route0 = %+v", routes[0])
	}
	if routes[1].Destination != "2001:db8::/32" || routes[1].Gateway != "" ||
		routes[1].Interface != "Ethernet 2" || routes[1].Metric != 10 {
		t.Fatalf("route1 = %+v", routes[1])
	}
}

func TestParseIfTable(t *testing.T) {
	table := mibIfTable{NumEntries: 1}
	table.Table[0].Index = 9
	table.Table[0].Mtu = 1500
	table.Table[0].OperStatus = 1
	table.Table[0].InOctets = 1234
	table.Table[0].OutOctets = 5678
	raw := unsafe.Slice((*byte)(unsafe.Pointer(&table)), int(unsafe.Sizeof(table)))
	rows := parseIfTable(raw)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].Index != 9 || rows[0].Mtu != 1500 || rows[0].OperStatus != 1 ||
		rows[0].InOctets != 1234 || rows[0].OutOctets != 5678 {
		t.Fatalf("row = %+v", rows[0])
	}
	if got := parseIfTable(raw[:ifTableHdr]); len(got) != 0 {
		t.Fatalf("truncated table should be empty, got %+v", got)
	}
}

func TestCalculateCPUPercent(t *testing.T) {
	prev := systemTimes{Idle: 100, Kernel: 200, User: 100}
	cur := systemTimes{Idle: 150, Kernel: 300, User: 200}
	pct, ok := calculateCPUPercent(prev, cur)
	if !ok || pct != 75 {
		t.Fatalf("pct = %v, %v; want 75", pct, ok)
	}
	if _, ok := calculateCPUPercent(cur, cur); ok {
		t.Fatal("zero delta should not produce a percentage")
	}
}

func TestParseNetshFirewallState(t *testing.T) {
	on, known := parseNetshFirewallState("Domain Profile Settings:\r\n\r\nState                                 ON\r\n")
	if !on || !known {
		t.Fatalf("ON parse = %v, %v", on, known)
	}
	on, known = parseNetshFirewallState("State OFF\n")
	if on || !known {
		t.Fatalf("OFF parse = %v, %v", on, known)
	}
	if _, known := parseNetshFirewallState("unexpected output"); known {
		t.Fatal("unrecognized output should not be known")
	}
}

func TestParseManagedRuleNames(t *testing.T) {
	output := "Rule Name: NexPanel-1\nRule Name: NexPanel-2\nRule Name: NexPanel-1\nComment: mentions NexPanel-x and NexPanel-\n"
	names := parseManagedRuleNames(output)
	want := []string{"NexPanel-1", "NexPanel-2", "NexPanel-x"}
	if len(names) != len(want) {
		t.Fatalf("names = %v", names)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("names[%d] = %q, want %q", i, names[i], want[i])
		}
	}
}

func TestNormalizeFirewallRules(t *testing.T) {
	rules, e := normalizeFirewallRules([]contract.FirewallRule{
		{Action: "allow", Protocol: "TCP", Port: "80:90", Source: "192.168.1.0/24", Comment: "web"},
		{Action: "deny", Protocol: "any", Source: "any"},
		{Action: "drop", Protocol: "icmp"},
	})
	if e != nil {
		t.Fatalf("normalize: %v", e)
	}
	if len(rules) != 3 {
		t.Fatalf("rules = %+v", rules)
	}
	if rules[0].Name != "NexPanel-1" || rules[0].Action != "allow" || rules[0].Protocol != "tcp" ||
		rules[0].Port != "80-90" || rules[0].Source != "192.168.1.0/24" {
		t.Fatalf("rule0 = %+v", rules[0])
	}
	if rules[1].Action != "block" || rules[1].Protocol != "any" || rules[1].Source != "any" {
		t.Fatalf("rule1 = %+v", rules[1])
	}
	if rules[2].Protocol != "icmpv4" {
		t.Fatalf("rule2 = %+v", rules[2])
	}

	bad := []contract.FirewallRule{
		{Action: "maybe", Protocol: "tcp"},
		{Action: "allow", Protocol: "sctp"},
		{Action: "allow", Protocol: "icmp", Port: "80"},
		{Action: "allow", Protocol: "tcp", Port: "99999"},
		{Action: "allow", Protocol: "tcp", Source: "not-an-ip"},
		{Action: "allow", Protocol: "tcp", Comment: "bad\"quote"},
	}
	for i, rule := range bad {
		if _, e := normalizeFirewallRules([]contract.FirewallRule{rule}); e == nil {
			t.Errorf("bad rule %d accepted: %+v", i, rule)
		}
	}
	args := firewallRuleArgs("NexPanel-1", rules[0])
	joined := strings.Join(args, " ")
	for _, want := range []string{"name=NexPanel-1", "action=allow", "protocol=tcp", "localport=80-90", "remoteip=192.168.1.0/24", "comment=web"} {
		if !strings.Contains(joined, want) {
			t.Errorf("firewall args missing %q: %v", want, args)
		}
	}
}

func TestNormalizeNetworkPlan(t *testing.T) {
	plan, e := normalizeNetworkPlan(contract.NetworkPlan{
		Interface: "Ethernet 2",
		Addresses: []string{"192.168.1.10/24", "192.168.1.10/24", "2001:db8::5/64"},
		Gateway:   "192.168.1.1",
		DNS:       []string{"8.8.8.8", "8.8.8.8", "2001:4860:4860::8888"},
		MTU:       1500,
		Comment:   "test",
	})
	if e != nil {
		t.Fatalf("normalize plan: %v", e)
	}
	if len(plan.Addresses) != 2 || plan.Addresses[0] != "192.168.1.10/24" ||
		plan.Addresses[1] != "2001:db8::5/64" {
		t.Fatalf("addresses = %v", plan.Addresses)
	}
	if len(plan.DNS) != 2 || plan.Gateway != "192.168.1.1" {
		t.Fatalf("plan = %+v", plan)
	}
	bad := []contract.NetworkPlan{
		{Interface: ""},
		{Interface: "Ethernet", Addresses: []string{"192.168.1.1"}},
		{Interface: "Ethernet", Gateway: "999.1.1.1"},
		{Interface: "Ethernet", DNS: []string{"1.2.3.4/32"}},
		{Interface: "Ethernet", MTU: 10},
		{Interface: "Ethernet", Comment: "line\nbreak"},
		{Interface: "bad\"name"},
	}
	for i, p := range bad {
		if _, e := normalizeNetworkPlan(p); e == nil {
			t.Errorf("bad plan %d accepted: %+v", i, p)
		}
	}
}

func TestParseTaskSchedule(t *testing.T) {
	cases := []struct {
		spec      string
		sc, mo    string
		day, st   string
		canonical string
	}{
		{"@hourly", "HOURLY", "1", "", "00:00", "@hourly"},
		{"hourly", "HOURLY", "1", "", "00:00", "@hourly"},
		{"@daily 02:00", "DAILY", "1", "", "02:00", "@daily 02:00"},
		{"daily", "DAILY", "1", "", "00:00", "@daily 00:00"},
		{"@weekly MON 03:15", "WEEKLY", "1", "MON", "03:15", "@weekly MON 03:15"},
		{"@weekly 04:00", "WEEKLY", "1", "SUN", "04:00", "@weekly SUN 04:00"},
		{"@weekly MON,WED", "WEEKLY", "1", "MON,WED", "00:00", "@weekly MON,WED 00:00"},
		{"@every 15m", "MINUTE", "15", "", "00:00", "@every 15m"},
		{"@every 2h", "HOURLY", "2", "", "00:00", "@every 2h"},
		{"@every 24h", "DAILY", "1", "", "00:00", "@every 1d"},
		{"@every 48h", "DAILY", "2", "", "00:00", "@every 2d"},
		{"@every 90m", "MINUTE", "90", "", "00:00", "@every 90m"},
	}
	for _, tc := range cases {
		got, e := parseTaskSchedule(tc.spec)
		if e != nil {
			t.Errorf("%q: %v", tc.spec, e)
			continue
		}
		if got.SC != tc.sc || got.MO != tc.mo || got.Day != tc.day || got.ST != tc.st || got.Canonical != tc.canonical {
			t.Errorf("%q = %+v", tc.spec, got)
		}
	}
	bad := []string{"", "* * * * *", "*/5 * * * *", "0 2 * * *", "@weekly FOO", "@every 30s", "@every 30h", "monthly", "@daily 25:00"}
	for _, spec := range bad {
		if _, e := parseTaskSchedule(spec); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("%q accepted or wrong error: %v", spec, e)
		} else if strings.Contains(spec, "*") && !strings.Contains(strings.ToLower(e.Message), "cron") {
			t.Errorf("%q error does not mention cron: %v", spec, e)
		}
	}
	if _, e := parseTaskSchedule("* * * * *"); e == nil || !strings.Contains(strings.ToLower(e.Message), "cron") {
		t.Fatalf("cron rejection = %v", e)
	}
}

func TestParseSchtasksTime(t *testing.T) {
	cases := map[string]string{
		"2:00:00 AM":  "02:00",
		"11:30:00 PM": "23:30",
		"14:05":       "14:05",
		"14:05:09":    "14:05",
	}
	for in, want := range cases {
		got, ok := parseSchtasksTime(in)
		if !ok || got != want {
			t.Errorf("parseSchtasksTime(%q) = %q, %v", in, got, ok)
		}
	}
	if _, ok := parseSchtasksTime("tomorrow"); ok {
		t.Error("garbage time accepted")
	}
}

func TestNormalizeSchtasksDays(t *testing.T) {
	cases := map[string]string{
		"Monday, Wednesday": "MON,WED",
		"MON, FRI":          "MON,FRI",
		"":                  "",
		"Funday":            "",
	}
	for in, want := range cases {
		if got := normalizeSchtasksDays(in); got != want {
			t.Errorf("normalizeSchtasksDays(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseSchtasksListEnglishHeader(t *testing.T) {
	csv := "TaskName,Status,Task To Run,Schedule Type,Start Time,Days,Scheduled Task State\n" +
		`\NexPanel-Backup,Ready,"C:\Program Files\NexPanel\nexpanel.exe backup",Daily,2:00:00 AM,,Enabled` + "\n" +
		`\NexPanel-Off,Disabled,"C:\nexpanel.exe",Weekly,3:15:00 PM,,Disabled` + "\n"
	tasks := parseSchtasksList([]byte(csv))
	if len(tasks) != 2 {
		t.Fatalf("tasks = %+v", tasks)
	}
	if tasks[0].ID != "NexPanel-Backup" || tasks[0].Schedule != "@daily 02:00" ||
		tasks[0].Command != `C:\Program Files\NexPanel\nexpanel.exe backup` ||
		!tasks[0].Enabled || tasks[0].Manager != "schtasks" {
		t.Fatalf("task0 = %+v", tasks[0])
	}
	if tasks[1].ID != "NexPanel-Off" || tasks[1].Schedule != "@weekly 15:15" || tasks[1].Enabled {
		t.Fatalf("task1 = %+v", tasks[1])
	}
}

func TestParseSchtasksListFallbacks(t *testing.T) {
	// /FO CSV /NH output: no header, three columns.
	nh := "\\Microsoft\\Windows\\Update,4:00:00 AM,Ready\n\\NexPanel-A,N/A,Disabled\n"
	tasks := parseSchtasksList([]byte(nh))
	if len(tasks) != 2 || tasks[0].ID != `Microsoft\Windows\Update` || !tasks[0].Enabled {
		t.Fatalf("nh tasks = %+v", tasks)
	}
	if tasks[1].ID != "NexPanel-A" || tasks[1].Enabled || tasks[1].Schedule != "unknown" {
		t.Fatalf("nh task1 = %+v", tasks[1])
	}

	// Verbose output with localized header: first row is skipped, columns are
	// read at the fixed /V positions.
	row := make([]string, 33)
	row[0] = "HOST"
	row[1] = `\NexPanel-Localized`
	row[3] = "Ready"
	row[8] = "C:\\nexpanel.exe"
	row[11] = "Enabled"
	row[24] = "Daily"
	row[25] = "2:00:00 AM"
	header := make([]string, 33)
	for i := range header {
		header[i] = "col"
	}
	data := strings.Join(header, ",") + "\n" + strings.Join(row, ",") + "\n"
	tasks = parseSchtasksList([]byte(data))
	if len(tasks) != 1 {
		t.Fatalf("localized tasks = %+v", tasks)
	}
	if tasks[0].ID != "NexPanel-Localized" || tasks[0].Schedule != "@daily 02:00" ||
		tasks[0].Command != "C:\\nexpanel.exe" || !tasks[0].Enabled {
		t.Fatalf("localized task = %+v", tasks[0])
	}
}

func TestPackageOutputParsers(t *testing.T) {
	winget := "Name      Id             Version Available Source\n" +
		"-------------------------------------------------------\n" +
		"Git       Git.Git        2.45.2  2.46.0    winget\n" +
		"OpenSSH   OpenSSH.OpenSSH 9.5.0.0           winget\n"
	if v, ok := parseWingetList(winget, "Git.Git"); !ok || v != "2.45.2" {
		t.Fatalf("winget parsed %q, %v", v, ok)
	}
	if _, ok := parseWingetList(winget, "Missing.Package"); ok {
		t.Fatal("missing winget package matched")
	}
	choco := "git|2.45.2\nchocolatey|2.0.0\n"
	if v, ok := parseChocoList(choco, "git"); !ok || v != "2.45.2" {
		t.Fatalf("choco parsed %q, %v", v, ok)
	}
	if _, ok := parseChocoList(choco, "nope"); ok {
		t.Fatal("missing choco package matched")
	}
}

func TestTaskValidation(t *testing.T) {
	if e := validateTaskID("NexPanelBackup"); e != nil {
		t.Fatalf("valid id: %v", e)
	}
	for _, id := range []string{"", "a b", "a/b", "..", "x\x00y", strings.Repeat("a", 65)} {
		if e := validateTaskID(id); e == nil {
			t.Errorf("invalid id accepted: %q", id)
		}
	}
	if e := validateTaskName("NexPanel Backup"); e != nil {
		t.Fatalf("valid name: %v", e)
	}
	if e := validateTaskName("bad\nname"); e == nil {
		t.Error("control character name accepted")
	}
	if e := validateTaskCommand(`C:\Program Files\NexPanel\nexpanel.exe backup`); e != nil {
		t.Fatalf("valid command: %v", e)
	}
	for _, cmd := range []string{"", "line\nbreak", strings.Repeat("x", 1025)} {
		if e := validateTaskCommand(cmd); e == nil {
			t.Errorf("invalid command accepted: %q", cmd)
		}
	}
	if !validOperationID("network.apply:123-1") || !validOperationID("firewall.apply:123-2") {
		t.Error("valid operation ids rejected")
	}
	for _, id := range []string{"network.apply:../x", "other.apply:1-2", "network.apply:x-1"} {
		if validOperationID(id) {
			t.Errorf("invalid operation id accepted: %q", id)
		}
	}
}

func TestServiceStateName(t *testing.T) {
	cases := map[uint32]string{1: "stopped", 2: "start_pending", 3: "stop_pending", 4: "running", 5: "continue_pending", 6: "pause_pending", 7: "paused", 99: "unknown"}
	for in, want := range cases {
		if got := serviceStateName(in); got != want {
			t.Errorf("serviceStateName(%d) = %q, want %q", in, got, want)
		}
	}
}

func equalArgs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestNetshArgumentBuilders(t *testing.T) {
	cases := []struct {
		name string
		got  []string
		want []string
	}{
		{
			"v4 set with gateway",
			netshV4SetAddressArgs("Ethernet 2", "192.168.1.10", 24, "192.168.1.1"),
			[]string{"interface", "ipv4", "set", "address", "name=Ethernet 2", "source=static", "address=192.168.1.10", "mask=255.255.255.0", "gateway=192.168.1.1", "gwmetric=1"},
		},
		{
			"v4 set without gateway",
			netshV4SetAddressArgs("Ethernet", "10.0.0.2", 30, ""),
			[]string{"interface", "ipv4", "set", "address", "name=Ethernet", "source=static", "address=10.0.0.2", "mask=255.255.255.252"},
		},
		{
			"v4 add",
			netshV4AddAddressArgs("Ethernet", "10.0.0.3", 24),
			[]string{"interface", "ipv4", "add", "address", "name=Ethernet", "address=10.0.0.3", "mask=255.255.255.0"},
		},
		{
			"v4 delete",
			netshV4DeleteAddressArgs("Ethernet", "10.0.0.3"),
			[]string{"interface", "ipv4", "delete", "address", "name=Ethernet", "address=10.0.0.3"},
		},
		{
			"v6 set",
			netshV6SetAddressArgs("Ethernet", "2001:db8::5/64"),
			[]string{"interface", "ipv6", "set", "address", "interface=Ethernet", "address=2001:db8::5/64"},
		},
		{
			"v6 add",
			netshV6AddAddressArgs("Ethernet", "2001:db8::6/64"),
			[]string{"interface", "ipv6", "add", "address", "interface=Ethernet", "address=2001:db8::6/64"},
		},
		{
			"v6 delete",
			netshV6DeleteAddressArgs("Ethernet", "2001:db8::6/64"),
			[]string{"interface", "ipv6", "delete", "address", "interface=Ethernet", "address=2001:db8::6/64"},
		},
		{
			"v4 dns set",
			netshV4SetDNSArgs("Ethernet", "8.8.8.8"),
			[]string{"interface", "ipv4", "set", "dns", "name=Ethernet", "source=static", "address=8.8.8.8", "register=primary"},
		},
		{
			"v4 dns add",
			netshV4AddDNSArgs("Ethernet", "1.1.1.1", 2),
			[]string{"interface", "ipv4", "add", "dns", "name=Ethernet", "address=1.1.1.1", "index=2"},
		},
		{
			"v6 dns set",
			netshV6SetDNSArgs("Ethernet", "2001:4860:4860::8888"),
			[]string{"interface", "ipv6", "set", "dnsservers", "name=Ethernet", "source=static", "address=2001:4860:4860::8888", "register=primary"},
		},
		{
			"v6 dns add",
			netshV6AddDNSArgs("Ethernet", "2001:4860:4860::8844", 2),
			[]string{"interface", "ipv6", "add", "dnsservers", "name=Ethernet", "address=2001:4860:4860::8844", "index=2"},
		},
		{
			"mtu",
			netshSetMTUArgs("Ethernet", "ipv4", 1400),
			[]string{"interface", "ipv4", "set", "subinterface", "interface=Ethernet", "mtu=1400", "store=persistent"},
		},
		{
			"default route add",
			netshAddDefaultRouteArgs("Ethernet", "ipv4", "10.0.0.1"),
			[]string{"interface", "ipv4", "add", "route", "prefix=0.0.0.0/0", "interface=Ethernet", "nexthop=10.0.0.1", "metric=1", "store=persistent"},
		},
		{
			"default route delete",
			netshDeleteDefaultRouteArgs("Ethernet", "ipv6", "fe80::1"),
			[]string{"interface", "ipv6", "delete", "route", "prefix=::/0", "interface=Ethernet", "nexthop=fe80::1", "store=persistent"},
		},
	}
	for _, tc := range cases {
		if !equalArgs(tc.got, tc.want) {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, tc.got, tc.want)
		}
	}
}

func TestSchtasksCreateArgs(t *testing.T) {
	sched, e := parseTaskSchedule("@daily 02:00")
	if e != nil {
		t.Fatal(e)
	}
	got := schtasksCreateArgs("NexPanel-Backup", sched, `C:\Program Files\NexPanel\nexpanel.exe backup`)
	want := []string{"/Create", "/TN", "NexPanel-Backup", "/TR", `C:\Program Files\NexPanel\nexpanel.exe backup`,
		"/SC", "DAILY", "/MO", "1", "/ST", "02:00", "/RU", "SYSTEM", "/F"}
	if !equalArgs(got, want) {
		t.Fatalf("create args\n got %q\nwant %q", got, want)
	}
	weekly, e := parseTaskSchedule("@weekly MON,WED 03:15")
	if e != nil {
		t.Fatal(e)
	}
	got = schtasksCreateArgs("NexPanel-W", weekly, "cmd")
	if !strings.Contains(strings.Join(got, " "), "/SC WEEKLY /MO 1 /ST 03:15 /D MON,WED /RU SYSTEM /F") {
		t.Fatalf("weekly args = %v", got)
	}
	deleteArgs := firewallDeleteArgs("NexPanel-1")
	if !equalArgs(deleteArgs, []string{"advfirewall", "firewall", "delete", "rule", "name=NexPanel-1"}) {
		t.Fatalf("delete args = %v", deleteArgs)
	}
}

func TestAccessMaskTokenMapping(t *testing.T) {
	cases := []struct {
		mask  uint32
		token string
	}{
		{0, "N"},
		{accessMaskFileFull, "F"},
		{accessMaskFileModify, "M"},
		{accessMaskFileReadExecute, "RX"},
		{accessMaskFileRead, "R"},
		{accessMaskFileWrite, "W"},
		{accessMaskFileDelete, "D"},
		{accessMaskFileReadData | accessMaskFileWriteData, "RD,WD"},
		{accessMaskDelete | accessMaskReadControl, "DE,RC"},
		{accessMaskGenericAll, "GA"},
		{accessMaskFileReadData | 0x00000200, "0x00000201"},
	}
	for _, tc := range cases {
		got := accessMaskToTokens(tc.mask)
		if got != tc.token {
			t.Errorf("accessMaskToTokens(%#x) = %q, want %q", tc.mask, got, tc.token)
		}
		mask, ok := tokensToAccessMask(got)
		if !ok || mask != tc.mask {
			t.Errorf("round trip %q -> %#x, %v; want %#x", got, mask, ok, tc.mask)
		}
	}
	valid := map[string]uint32{
		"f":               accessMaskFileFull,
		"m":               accessMaskFileModify,
		"rx":              accessMaskFileReadExecute,
		"r":               accessMaskFileRead,
		"w":               accessMaskFileWrite,
		"d":               accessMaskFileDelete,
		"n":               0,
		"RD, WD":          accessMaskFileReadData | accessMaskFileWriteData,
		"wdac,wo,rc,de,s": accessMaskWriteDAC | accessMaskWriteOwner | accessMaskReadControl | accessMaskDelete | accessMaskSynchronize,
		"0x00120089":      accessMaskFileRead,
		" 0X1 ":           1,
		"ga, gr, gw, ge":  accessMaskGenericAll | accessMaskGenericRead | accessMaskGenericWrite | accessMaskGenericExecute,
		"as":              accessMaskSystemSecurity,
	}
	for text, want := range valid {
		got, ok := tokensToAccessMask(text)
		if !ok || got != want {
			t.Errorf("tokensToAccessMask(%q) = %#x, %v; want %#x", text, got, ok, want)
		}
	}
	invalid := []string{"", " ", "ZZ", "F,N", "N,R", "F,", ",F", "0x", "0x100000000", "0xZZ", "RD WD", "(F)", "MAXIMUM"}
	for _, text := range invalid {
		if mask, ok := tokensToAccessMask(text); ok {
			t.Errorf("tokensToAccessMask(%q) = %#x, true; want rejection", text, mask)
		}
	}
}

func TestParseACE(t *testing.T) {
	sid := make([]byte, 12)
	buf := make([]byte, 20)
	buf[0] = aceTypeAllowed
	buf[1] = 0x12 // CONTAINER_INHERIT_ACE | INHERITED_ACE
	binary.LittleEndian.PutUint16(buf[2:4], uint16(len(buf)))
	binary.LittleEndian.PutUint32(buf[4:8], accessMaskFileRead)
	copy(buf[8:], sid)
	aceType, flags, mask, gotSID, ok := parseACE(buf)
	if !ok || aceType != aceTypeAllowed || flags != 0x12 || mask != accessMaskFileRead || len(gotSID) != len(sid) {
		t.Fatalf("parseACE = %d %#x %#x len=%d ok=%v", aceType, flags, mask, len(gotSID), ok)
	}
	// Truncated, too-short and mismatched-size ACEs are rejected.
	if _, _, _, _, ok := parseACE(buf[:7]); ok {
		t.Error("short ACE accepted")
	}
	bad := append([]byte(nil), buf...)
	binary.LittleEndian.PutUint16(bad[2:4], uint16(len(bad)+4))
	if _, _, _, _, ok := parseACE(bad); ok {
		t.Error("ACE with oversized length accepted")
	}
	bad = append([]byte(nil), buf...)
	binary.LittleEndian.PutUint16(bad[2:4], 8)
	if _, _, _, _, ok := parseACE(bad[:8]); ok {
		t.Error("ACE without a full SID accepted")
	}
}

func TestValidateACLEntries(t *testing.T) {
	entries, e := validateACLEntries([]contract.ACLEntry{
		{Principal: "Administrator", Type: "allow", Permissions: "F"},
		{Principal: "S-1-5-32-544", Type: "DENY", Permissions: "RD,WD"},
		{Principal: "DOMAIN\\user", Type: "allow", Permissions: "0x00120089"},
	})
	if e != nil {
		t.Fatalf("validate: %v", e)
	}
	if len(entries) != 3 || entries[0].Mask != accessMaskFileFull ||
		entries[1].Type != "deny" || entries[1].Mask != 3 ||
		entries[2].Mask != accessMaskFileRead {
		t.Fatalf("entries = %+v", entries)
	}
	// The Inherited flag is advisory on write and is accepted (ignored).
	if out, e := validateACLEntries([]contract.ACLEntry{{Principal: "Admin", Type: "allow", Permissions: "F", Inherited: true}}); e != nil || len(out) != 1 {
		t.Fatalf("inherited advisory entry = %+v, %v", out, e)
	}
	// An empty list is a valid replacement (writes an empty DACL).
	if out, e := validateACLEntries(nil); e != nil || len(out) != 0 {
		t.Fatalf("empty list = %+v, %v", out, e)
	}
	bad := [][]contract.ACLEntry{
		{{Principal: "", Type: "allow", Permissions: "F"}},
		{{Principal: "bad\x00name", Type: "allow", Permissions: "F"}},
		{{Principal: "bad\"name", Type: "allow", Permissions: "F"}},
		{{Principal: "Admin", Type: "audit", Permissions: "F"}},
		{{Principal: "Admin", Type: "", Permissions: "F"}},
		{{Principal: "Admin", Type: "allow", Permissions: "ZZ"}},
	}
	for i, in := range bad {
		if _, e := validateACLEntries(in); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("bad entries %d = %v", i, e)
		}
	}
	tooMany := make([]contract.ACLEntry, maxACLEntries+1)
	for i := range tooMany {
		tooMany[i] = contract.ACLEntry{Principal: "Admin", Type: "allow", Permissions: "F"}
	}
	if _, e := validateACLEntries(tooMany); e == nil || e.Code != errs.InvalidArgument {
		t.Errorf("too many entries = %v", e)
	}
}

func TestNormalizeWindowsMode(t *testing.T) {
	cases := []struct {
		in       string
		readOnly bool
		canon    string
	}{
		{"0444", true, "0444"},
		{"444", true, "0444"},
		{"0666", false, "0666"},
		{"0644", false, "0644"},
		{"0640", false, "0640"},
		{"0600", false, "0600"},
		{"0555", true, "0555"},
		{"0755", false, "0755"},
		{"0000", true, "0000"},
	}
	for _, tc := range cases {
		ro, canon, e := normalizeWindowsMode(tc.in)
		if e != nil {
			t.Errorf("%q: %v", tc.in, e)
			continue
		}
		if ro != tc.readOnly || canon != tc.canon {
			t.Errorf("normalizeWindowsMode(%q) = %v, %q", tc.in, ro, canon)
		}
	}
	for _, in := range []string{"", "abc", "0888", "4755", "64", "00644", "-644", "0o644"} {
		if _, _, e := normalizeWindowsMode(in); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("invalid mode %q = %v", in, e)
		}
	}
}

func TestValidatePrincipal(t *testing.T) {
	for _, p := range []string{"Administrator", "DOMAIN\\user", "S-1-5-32-544", "NT AUTHORITY\\SYSTEM", "user@example.com"} {
		if e := validatePrincipal(p); e != nil {
			t.Errorf("principal %q rejected: %v", p, e)
		}
	}
	for _, p := range []string{"", " Admin", "Admin ", "bad\nname", "bad\x00name", "bad\"name", strings.Repeat("a", 257)} {
		if e := validatePrincipal(p); e == nil {
			t.Errorf("principal %q accepted", p)
		}
	}
}

func TestPermissionStructLayouts(t *testing.T) {
	if got := int(unsafe.Sizeof(aceHeader{})); got != 4 {
		t.Fatalf("ACE_HEADER size = %d, want 4", got)
	}
	if got := int(unsafe.Sizeof(trusteeW{})); got != 32 {
		t.Fatalf("TRUSTEE_W size = %d, want 32", got)
	}
	if got := int(unsafe.Offsetof(trusteeW{}.Name)); got != 24 {
		t.Fatalf("TRUSTEE_W.Name offset = %d, want 24", got)
	}
	if got := int(unsafe.Sizeof(explicitAccessW{})); got != 48 {
		t.Fatalf("EXPLICIT_ACCESS_W size = %d, want 48", got)
	}
	if got := int(unsafe.Offsetof(explicitAccessW{}.Trustee)); got != 16 {
		t.Fatalf("EXPLICIT_ACCESS_W.Trustee offset = %d, want 16", got)
	}
}

func TestAccountStructLayouts(t *testing.T) {
	if got := int(unsafe.Sizeof(userInfo1{})); got != 56 {
		t.Fatalf("USER_INFO_1 size = %d, want 56", got)
	}
	if got := int(unsafe.Offsetof(userInfo1{}.HomeDir)); got != 24 {
		t.Fatalf("USER_INFO_1.HomeDir offset = %d, want 24", got)
	}
	if got := int(unsafe.Offsetof(userInfo1{}.Flags)); got != 40 {
		t.Fatalf("USER_INFO_1.Flags offset = %d, want 40", got)
	}
	if got := int(unsafe.Sizeof(userInfo4{})); got != 192 {
		t.Fatalf("USER_INFO_4 size = %d, want 192", got)
	}
	if got := int(unsafe.Offsetof(userInfo4{}.UserSID)); got != 152 {
		t.Fatalf("USER_INFO_4.UserSID offset = %d, want 152", got)
	}
	if got := int(unsafe.Offsetof(userInfo4{}.PrimaryGroupID)); got != 160 {
		t.Fatalf("USER_INFO_4.PrimaryGroupID offset = %d, want 160", got)
	}
	if got := int(unsafe.Sizeof(localGroupInfo0{})); got != 8 {
		t.Fatalf("LOCALGROUP_INFO_0 size = %d, want 8", got)
	}
	if got := int(unsafe.Sizeof(localGroupInfo1{})); got != 16 {
		t.Fatalf("LOCALGROUP_INFO_1 size = %d, want 16", got)
	}
	if got := int(unsafe.Sizeof(userInfo1002{})); got != 4 {
		t.Fatalf("USER_INFO_1002 size = %d, want 4", got)
	}
	if got := int(unsafe.Sizeof(userInfo1003{})); got != 8 {
		t.Fatalf("USER_INFO_1003 size = %d, want 8", got)
	}
	if got := int(unsafe.Sizeof(userInfo1004{})); got != 8 {
		t.Fatalf("USER_INFO_1004 size = %d, want 8", got)
	}
}

func TestSIDHelpers(t *testing.T) {
	if rid, ok := sidLastRID("S-1-5-21-1-2-3-500"); !ok || rid != 500 {
		t.Fatalf("sidLastRID = %d, %v", rid, ok)
	}
	if rid, ok := sidLastRID("S-1-5-32-544"); !ok || rid != 544 {
		t.Fatalf("sidLastRID builtin = %d, %v", rid, ok)
	}
	if _, ok := sidLastRID("not-a-sid"); ok {
		t.Fatal("invalid SID parsed")
	}
	if !sidIsBuiltinUser("S-1-5-21-1-2-3-500") || !sidIsBuiltinUser("S-1-5-18") {
		t.Error("built-in users not detected")
	}
	if sidIsBuiltinUser("S-1-5-21-1-2-3-1001") || sidIsBuiltinUser("S-1-5-32-544") {
		t.Error("ordinary user misclassified")
	}
	if !sidIsBuiltinGroup("S-1-5-32-544") || !sidIsBuiltinGroup("S-1-5-21-1-2-3-513") {
		t.Error("built-in groups not detected")
	}
	if sidIsBuiltinGroup("S-1-5-21-1-2-3-1001") {
		t.Error("ordinary group misclassified")
	}
	if !sidIsBuiltinAdministrator("S-1-5-21-1-2-3-500") || sidIsBuiltinAdministrator("S-1-5-21-1-2-3-501") {
		t.Error("administrator detection failed")
	}
	// Synthetic SID: revision 1, 3 sub-authorities, authority 5, then 21, 1, 1001.
	sid := []byte{1, 3, 0, 0, 0, 0, 0, 5}
	for _, v := range []uint32{21, 1, 1001} {
		var b [4]byte
		binary.LittleEndian.PutUint32(b[:], v)
		sid = append(sid, b[:]...)
	}
	changed, ok := replaceSIDLastSubAuthority(sid, 513)
	if !ok || len(changed) != len(sid) || binary.LittleEndian.Uint32(changed[len(changed)-4:]) != 513 {
		t.Fatalf("replaceSIDLastSubAuthority = %v, %v", changed, ok)
	}
	if binary.LittleEndian.Uint32(sid[len(sid)-4:]) != 1001 {
		t.Fatal("replaceSIDLastSubAuthority mutated input")
	}
	if _, ok := replaceSIDLastSubAuthority([]byte{1, 0, 0, 0, 0, 0, 0, 5}, 513); ok {
		t.Fatal("empty SID accepted")
	}
}

func TestNormalizeUserChange(t *testing.T) {
	okCases := []contract.UserChange{
		{Action: "create", Username: "nexpanel-svc", Password: "Str0ng!Passw0rd", Home: `C:\Users\svc`, Groups: []string{"Users", "users", "Remote Desktop Users"}},
		{Action: "update", Username: "nexpanel-svc", Home: `C:\Users\svc`},
		{Action: "delete", Username: "nexpanel-svc"},
		{Action: "set_password", Username: "nexpanel-svc", Password: "Str0ng!Passw0rd"},
		{Action: "add_group", Username: "nexpanel-svc", Groups: []string{"Users"}},
		{Action: "remove_group", Username: "nexpanel-svc", Groups: []string{"Users"}},
		{Action: "lock", Username: "nexpanel-svc"},
		{Action: "unlock", Username: "nexpanel-svc"},
	}
	for _, in := range okCases {
		out, e := normalizeUserChange(in)
		if e != nil {
			t.Errorf("%s %s: %v", in.Action, in.Username, e)
			continue
		}
		if out.Action != in.Action || out.Username != in.Username {
			t.Errorf("normalized = %+v", out)
		}
		if in.Action == "create" && len(out.Groups) != 2 {
			t.Errorf("groups not deduplicated: %v", out.Groups)
		}
	}
	badCases := []contract.UserChange{
		{Action: "", Username: "u"},
		{Action: "explode", Username: "u"},
		{Action: "create", Username: "", Password: "x"},
		{Action: "create", Username: "bad/name", Password: "x"},
		{Action: "create", Username: strings.Repeat("a", 21), Password: "x"},
		{Action: "create", Username: "u", Password: ""},
		{Action: "create", Username: "u", Password: "bad\npass"},
		{Action: "create", Username: "u", Password: "x", UID: "1000"},
		{Action: "create", Username: "u", Password: "x", GID: "1000"},
		{Action: "create", Username: "u", Password: "x", System: true},
		{Action: "create", Username: "u", Password: "x", Shell: "/bin/bash"},
		{Action: "create", Username: "u", Password: "x", RemoveHome: true},
		{Action: "create", Username: "u", Password: "x", Groups: []string{"bad/group"}},
		{Action: "update", Username: "u"},
		{Action: "update", Username: "u", Password: "x"},
		{Action: "update", Username: "u", Groups: []string{"Users"}},
		{Action: "update", Username: "u", UID: "1"},
		{Action: "delete", Username: "u", Password: "x"},
		{Action: "delete", Username: "u", RemoveHome: true},
		{Action: "set_password", Username: "u"},
		{Action: "set_password", Username: "u", Password: "x", Home: `C:\x`},
		{Action: "add_group", Username: "u"},
		{Action: "add_group", Username: "u", Groups: []string{"g"}, Password: "x"},
		{Action: "lock", Username: "u", Groups: []string{"g"}},
	}
	for i, in := range badCases {
		if _, e := normalizeUserChange(in); e == nil {
			t.Errorf("bad user change %d accepted: %+v", i, in)
		}
	}
	// Unsupported field semantics are reported as UNSUPPORTED, not silently dropped.
	for _, in := range []contract.UserChange{
		{Action: "create", Username: "u", Password: "x", Shell: "/bin/sh"},
		{Action: "create", Username: "u", Password: "x", UID: "1000"},
		{Action: "create", Username: "u", Password: "x", GID: "1000"},
		{Action: "update", Username: "u", Home: `C:\x`, Groups: []string{"Users"}},
	} {
		if _, e := normalizeUserChange(in); e == nil || e.Code != errs.Unsupported {
			t.Errorf("expected UNSUPPORTED for %+v, got %v", in, e)
		}
	}
	// Password must never appear in validation errors.
	_, e := normalizeUserChange(contract.UserChange{Action: "create", Username: "u", Password: "bad\nsecret-value"})
	if e == nil || strings.Contains(e.Message, "secret-value") {
		t.Fatalf("password leaked in error: %v", e)
	}
}

func TestNormalizeGroupChange(t *testing.T) {
	okCases := []contract.GroupChange{
		{Action: "create", Name: "NexPanel Operators"},
		{Action: "delete", Name: "NexPanel Operators"},
		{Action: "delete", GID: "S-1-5-32-544"},
		{Action: "add_member", Name: "NexPanel Operators", Member: "nexpanel-svc"},
		{Action: "remove_member", Name: "NexPanel Operators", Member: "DOMAIN\\user"},
		{Action: "add_member", GID: "S-1-5-32-544", Member: "S-1-5-21-1-2-3-1001"},
	}
	for _, in := range okCases {
		if _, e := normalizeGroupChange(in); e != nil {
			t.Errorf("%+v: %v", in, e)
		}
	}
	badCases := []contract.GroupChange{
		{Action: "", Name: "g"},
		{Action: "add_group", Name: "g"},
		{Action: "create"},
		{Action: "create", Name: "bad/name"},
		{Action: "create", Name: "g", GID: "S-1-5-32-544"},
		{Action: "create", Name: "g", System: true},
		{Action: "create", Name: "g", Member: "u"},
		{Action: "delete"},
		{Action: "delete", Name: "g", Member: "u"},
		{Action: "add_member", Name: "g"},
		{Action: "add_member", Name: "g", Member: "bad\"member"},
		{Action: "remove_member", GID: "not-a-sid", Member: "u"},
	}
	for i, in := range badCases {
		if _, e := normalizeGroupChange(in); e == nil {
			t.Errorf("bad group change %d accepted: %+v", i, in)
		}
	}
}

func TestAccountStatusError(t *testing.T) {
	if e := accountStatusError(contract.CapUserApply, 0); e != nil {
		t.Fatalf("status 0 = %v", e)
	}
	cases := map[uint32]string{
		5: errs.PermissionDenied, nerrUserNotFound: errs.NotFound, nerrGroupNotFound: errs.NotFound,
		nerrUserExists: errs.Conflict, nerrGroupExists: errs.Conflict, 1378: errs.Conflict,
		1377: errs.NotFound, 1325: errs.InvalidArgument, 2245: errs.InvalidArgument,
	}
	for status, want := range cases {
		e := accountStatusError(contract.CapUserApply, status)
		if e == nil || e.Code != want {
			t.Errorf("status %d = %v, want %s", status, e, want)
		}
	}
	if e := accountStatusError(contract.CapUserApply, 999); e == nil || e.Code != errs.OSOperationFailed {
		t.Errorf("unknown status = %v", e)
	}
}
