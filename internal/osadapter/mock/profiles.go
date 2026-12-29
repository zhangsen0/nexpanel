package mock

import (
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

const (
	kib = 1024
	mib = 1024 * kib
	gib = 1024 * mib
)

// SupportedProfiles lists the OS profiles the mock can simulate.
var SupportedProfiles = []string{
	"linux-debian", "linux-ubuntu", "linux-alpine", "linux-rhel", "windows",
}

type profile struct {
	key             string
	identity        contract.OSIdentity
	serviceManager  string
	schedulerMgr    string
	firewallBackend string
	owners          [2]string // owner, group used for FileEntry
	managers        []contract.PackageManager
	packages        map[string]contract.PackageInfo
	processes       []contract.ProcessInfo
	services        []contract.ServiceInfo
	interfaces      []contract.InterfaceInfo
	routes          []contract.RouteInfo
	disks           []contract.DiskInfo
	tasks           []contract.ScheduledTask
	firewall        contract.FirewallInfo
	metrics         contract.Metrics
	users           []contract.UserInfo
	groups          []contract.GroupInfo
}

func disk(device, mountPoint, fs string, total, used uint64) contract.DiskInfo {
	avail := total - used
	pct := 0.0
	if total > 0 {
		pct = float64(used) / float64(total) * 100
	}
	return contract.DiskInfo{
		Device: device, MountPoint: mountPoint, Filesystem: fs,
		Total: total, Used: used, Available: avail, UsedPct: pct,
	}
}

func pkg(name, version, manager string) contract.PackageInfo {
	return contract.PackageInfo{Name: name, Version: version, Status: "installed", Manager: manager}
}

func svc(name, display, state string, enabled bool, manager, desc string) contract.ServiceInfo {
	return contract.ServiceInfo{
		Name: name, DisplayName: display, State: state, Enabled: enabled,
		Manager: manager, Description: desc,
	}
}

func proc(pid, ppid int, name, user, state string, cpu float64, rss uint64, command, started string) contract.ProcessInfo {
	return contract.ProcessInfo{
		PID: pid, PPID: ppid, Name: name, User: user, State: state,
		CPUPercent: cpu, MemoryRSS: rss, Command: command, StartedAt: started,
	}
}

func fwRule(action, protocol, port, source string) map[string]any {
	return map[string]any{"action": action, "protocol": protocol, "port": port, "source": source}
}

func buildProfile(key string) (*profile, bool) {
	switch key {
	case "linux-debian":
		return debianProfile(), true
	case "linux-ubuntu":
		return ubuntuProfile(), true
	case "linux-alpine":
		return alpineProfile(), true
	case "linux-rhel":
		return rhelProfile(), true
	case "windows":
		return windowsProfile(), true
	default:
		return nil, false
	}
}

func linuxIdentity(distro, version, hostname, kernel string) contract.OSIdentity {
	return contract.OSIdentity{
		OS: "linux", Distro: distro, Version: version, Arch: "amd64",
		Hostname: hostname, Kernel: kernel, IsAdmin: true,
	}
}

func linuxInterfaces(mac, addr string) ([]contract.InterfaceInfo, []contract.RouteInfo, string, string) {
	ifaces := []contract.InterfaceInfo{
		{
			Name: "lo", Up: true, MTU: 65536,
			Addresses: []string{"127.0.0.1/8", "::1/128"},
			RxBytes:   1024 * mib, TxBytes: 1024 * mib,
		},
		{
			Name: "eth0", MAC: mac, Up: true, MTU: 1500,
			Addresses: []string{addr, "fe80::42:acff:fe11:2/64"},
			RxBytes:   3 * gib, TxBytes: 700 * mib,
		},
	}
	routes := []contract.RouteInfo{
		{Destination: "0.0.0.0/0", Gateway: "10.0.2.2", Interface: "eth0", Metric: 100},
		{Destination: "10.0.2.0/24", Interface: "eth0", Metric: 100},
	}
	return ifaces, routes, "10.0.2.2", "10.0.2.15/24"
}

func debianProfile() *profile {
	ifaces, routes, _, _ := linuxInterfaces("02:42:ac:11:00:02", "10.0.2.15/24")
	return &profile{
		key:             "linux-debian",
		identity:        linuxIdentity("debian", "12", "debian-mock", "6.1.0-18-amd64"),
		serviceManager:  "systemd",
		schedulerMgr:    "cron",
		firewallBackend: "nftables",
		owners:          [2]string{"root", "root"},
		managers:        []contract.PackageManager{{Name: "apt", Path: "/usr/bin/apt-get"}},
		packages: map[string]contract.PackageInfo{
			"openssh-server": pkg("openssh-server", "1:9.2p1-2+deb12u2", "apt"),
			"nginx":          pkg("nginx", "1.22.1-9", "apt"),
			"curl":           pkg("curl", "7.88.1-10+deb12u5", "apt"),
			"python3":        pkg("python3", "3.11.2-1+b1", "apt"),
			"cron":           pkg("cron", "3.0pl1-162", "apt"),
			"apt":            pkg("apt", "2.6.1", "apt"),
		},
		processes: []contract.ProcessInfo{
			proc(1, 0, "systemd", "root", "S", 0.1, 12*mib, "/sbin/init", "2024-01-01T00:00:00Z"),
			proc(312, 1, "systemd-journald", "root", "S", 0.0, 28*mib, "/lib/systemd/systemd-journald", "2024-01-01T00:00:00Z"),
			proc(420, 1, "sshd", "root", "S", 0.0, 9*mib, "sshd: /usr/sbin/sshd -D [listener]", "2024-01-01T00:00:02Z"),
			proc(512, 1, "cron", "root", "S", 0.0, 4*mib, "/usr/sbin/cron -f", "2024-01-01T00:00:02Z"),
			proc(640, 1, "nginx", "www-data", "S", 0.1, 14*mib, "nginx: master process /usr/sbin/nginx -g daemon off;", "2024-01-01T00:00:03Z"),
			proc(641, 640, "nginx", "www-data", "S", 0.2, 18*mib, "nginx: worker process", "2024-01-01T00:00:03Z"),
			proc(800, 1, "nexpanel", "root", "S", 0.4, 22*mib, "/usr/local/bin/paneld --config /etc/nexpanel/config.yaml", "2024-01-01T00:00:05Z"),
		},
		services: []contract.ServiceInfo{
			svc("ssh", "ssh", "running", true, "systemd", "OpenBSD Secure Shell server"),
			svc("nginx", "nginx", "running", true, "systemd", "A high performance web server"),
			svc("cron", "cron", "running", true, "systemd", "Regular background program processing daemon"),
			svc("systemd-resolved", "systemd-resolved", "running", true, "systemd", "Network Name Resolution"),
			svc("docker", "docker", "dead", false, "systemd", "Docker Application Container Engine"),
		},
		interfaces: ifaces,
		routes:     routes,
		disks: []contract.DiskInfo{
			disk("/dev/vda1", "/", "ext4", 50*gib, 18*gib),
			disk("/dev/vdb1", "/data", "xfs", 100*gib, 42*gib),
		},
		tasks: []contract.ScheduledTask{
			{ID: "apt-daily", Name: "apt-daily", Schedule: "0 6 * * *", Command: "apt-get update", Enabled: true, Manager: "cron"},
			{ID: "logrotate", Name: "logrotate", Schedule: "15 3 * * *", Command: "/usr/sbin/logrotate /etc/logrotate.conf", Enabled: true, Manager: "cron"},
		},
		firewall: contract.FirewallInfo{
			Backend: "nftables", Enabled: true,
			Rules: []any{
				fwRule("allow", "tcp", "22", "any"),
				fwRule("allow", "tcp", "80", "any"),
				fwRule("allow", "tcp", "443", "any"),
			},
		},
		metrics: contract.Metrics{
			UptimeSeconds: 864000, Load1: 0.42, Load5: 0.38, Load15: 0.31,
			CPUPercent: 12.5, CPUCount: 4,
			MemTotal: 8 * gib, MemAvailable: 5632 * mib, MemUsed: 2560 * mib, MemPercent: 31.25,
			SwapTotal: 2 * gib, SwapUsed: 0,
			NetRxBytes: 3 * gib, NetTxBytes: 700 * mib,
		},
	}
}

func ubuntuProfile() *profile {
	ifaces, routes, _, _ := linuxInterfaces("02:42:ac:11:00:04", "10.0.2.16/24")
	return &profile{
		key:             "linux-ubuntu",
		identity:        linuxIdentity("ubuntu", "24.04", "ubuntu-mock", "6.8.0-31-generic"),
		serviceManager:  "systemd",
		schedulerMgr:    "cron",
		firewallBackend: "ufw",
		owners:          [2]string{"root", "root"},
		managers:        []contract.PackageManager{{Name: "apt", Path: "/usr/bin/apt-get"}},
		packages: map[string]contract.PackageInfo{
			"openssh-server": pkg("openssh-server", "1:9.6p1-3ubuntu13", "apt"),
			"nginx":          pkg("nginx", "1.24.0-2ubuntu7", "apt"),
			"snapd":          pkg("snapd", "2.62+24.04", "apt"),
			"curl":           pkg("curl", "8.5.0-2ubuntu10", "apt"),
			"python3":        pkg("python3", "3.12.3-0ubuntu2", "apt"),
		},
		processes: []contract.ProcessInfo{
			proc(1, 0, "systemd", "root", "S", 0.1, 11*mib, "/sbin/init", "2024-01-01T00:00:00Z"),
			proc(344, 1, "systemd-journald", "root", "S", 0.0, 26*mib, "/usr/lib/systemd/systemd-journald", "2024-01-01T00:00:00Z"),
			proc(510, 1, "snapd", "root", "S", 0.2, 35*mib, "/usr/lib/snapd/snapd", "2024-01-01T00:00:04Z"),
			proc(612, 1, "sshd", "root", "S", 0.0, 8*mib, "sshd: /usr/sbin/sshd -D [listener]", "2024-01-01T00:00:03Z"),
			proc(700, 1, "cron", "root", "S", 0.0, 4*mib, "/usr/sbin/cron -f -P", "2024-01-01T00:00:03Z"),
			proc(820, 1, "nginx", "www-data", "S", 0.1, 15*mib, "nginx: master process /usr/sbin/nginx -g daemon off;", "2024-01-01T00:00:05Z"),
			proc(821, 820, "nginx", "www-data", "S", 0.3, 19*mib, "nginx: worker process", "2024-01-01T00:00:05Z"),
			proc(900, 1, "unattended-upgr", "root", "S", 0.0, 12*mib, "/usr/bin/python3 /usr/share/unattended-upgrades/unattended-upgrade-shutdown", "2024-01-01T00:00:06Z"),
			proc(950, 1, "nexpanel", "root", "S", 0.5, 23*mib, "/usr/local/bin/paneld --config /etc/nexpanel/config.yaml", "2024-01-01T00:00:07Z"),
		},
		services: []contract.ServiceInfo{
			svc("ssh", "ssh", "running", true, "systemd", "OpenBSD Secure Shell server"),
			svc("nginx", "nginx", "running", true, "systemd", "A high performance web server"),
			svc("cron", "cron", "running", true, "systemd", "Regular background program processing daemon"),
			svc("snapd", "snapd", "running", true, "systemd", "Snap Daemon"),
			svc("unattended-upgrades", "unattended-upgrades", "running", true, "systemd", "Unattended Upgrades Shutdown"),
		},
		interfaces: ifaces,
		routes:     routes,
		disks: []contract.DiskInfo{
			disk("/dev/vda1", "/", "ext4", 80*gib, 22*gib),
		},
		tasks: []contract.ScheduledTask{
			{ID: "snap-refresh", Name: "snap-refresh", Schedule: "0 4 * * *", Command: "snap refresh", Enabled: true, Manager: "cron"},
			{ID: "apt-daily", Name: "apt-daily", Schedule: "0 6 * * *", Command: "apt-get update", Enabled: true, Manager: "cron"},
		},
		firewall: contract.FirewallInfo{
			Backend: "ufw", Enabled: true,
			Rules: []any{
				fwRule("allow", "tcp", "22", "any"),
				fwRule("allow", "tcp", "80", "any"),
				fwRule("allow", "tcp", "443", "any"),
			},
		},
		metrics: contract.Metrics{
			UptimeSeconds: 172800, Load1: 0.8, Load5: 0.65, Load15: 0.55,
			CPUPercent: 22.0, CPUCount: 8,
			MemTotal: 16 * gib, MemAvailable: 9 * gib, MemUsed: 7 * gib, MemPercent: 43.75,
			SwapTotal: 4 * gib, SwapUsed: 256 * mib,
			NetRxBytes: 3 * gib, NetTxBytes: 700 * mib,
		},
	}
}

func alpineProfile() *profile {
	return &profile{
		key:             "linux-alpine",
		identity:        linuxIdentity("alpine", "3.20", "alpine-mock", "6.6.31-0-lts"),
		serviceManager:  "openrc",
		schedulerMgr:    "cron",
		firewallBackend: "iptables",
		owners:          [2]string{"root", "root"},
		managers:        []contract.PackageManager{{Name: "apk", Path: "/sbin/apk"}},
		packages: map[string]contract.PackageInfo{
			"busybox":           pkg("busybox", "1.36.1-r29", "apk"),
			"musl":              pkg("musl", "1.2.5-r1", "apk"),
			"alpine-baselayout": pkg("alpine-baselayout", "3.6.5-r0", "apk"),
			"openssh":           pkg("openssh", "9.7_p1-r4", "apk"),
			"nginx":             pkg("nginx", "1.26.1-r0", "apk"),
		},
		processes: []contract.ProcessInfo{
			proc(1, 0, "init", "root", "S", 0.0, 2*mib, "/sbin/init", "2024-01-01T00:00:00Z"),
			proc(190, 1, "syslogd", "root", "S", 0.0, 1*mib, "/sbin/syslogd -n", "2024-01-01T00:00:01Z"),
			proc(210, 1, "crond", "root", "S", 0.0, 1*mib, "/usr/sbin/crond -f -c /etc/crontabs", "2024-01-01T00:00:01Z"),
			proc(233, 1, "sshd", "root", "S", 0.0, 4*mib, "/usr/sbin/sshd -D", "2024-01-01T00:00:02Z"),
			proc(310, 1, "nginx", "nginx", "S", 0.1, 6*mib, "nginx: master process /usr/sbin/nginx -g daemon off;", "2024-01-01T00:00:03Z"),
			proc(320, 1, "nexpanel", "root", "S", 0.3, 9*mib, "/usr/local/bin/paneld", "2024-01-01T00:00:04Z"),
		},
		services: []contract.ServiceInfo{
			svc("sshd", "sshd", "running", true, "openrc", "OpenSSH secure shell server"),
			svc("crond", "crond", "running", true, "openrc", "Periodic command scheduler"),
			svc("networking", "networking", "running", true, "openrc", "Network configuration"),
			svc("nginx", "nginx", "stopped", true, "openrc", "A high performance web server"),
		},
		interfaces: []contract.InterfaceInfo{
			{Name: "lo", Up: true, MTU: 65536, Addresses: []string{"127.0.0.1/8"}, RxBytes: 512 * kib, TxBytes: 512 * kib},
			{Name: "eth0", MAC: "02:42:ac:11:00:03", Up: true, MTU: 1500, Addresses: []string{"172.17.0.2/16"}, RxBytes: 512 * mib, TxBytes: 128 * mib},
		},
		routes: []contract.RouteInfo{
			{Destination: "0.0.0.0/0", Gateway: "172.17.0.1", Interface: "eth0", Metric: 100},
			{Destination: "172.17.0.0/16", Interface: "eth0", Metric: 100},
		},
		disks: []contract.DiskInfo{
			disk("/dev/vda1", "/", "ext4", 20*gib, 4*gib),
		},
		tasks: []contract.ScheduledTask{
			{ID: "apk-daily", Name: "apk-daily", Schedule: "0 3 * * *", Command: "apk update", Enabled: true, Manager: "cron"},
			{ID: "logrotate", Name: "logrotate", Schedule: "0 0 * * 0", Command: "/usr/sbin/logrotate /etc/logrotate.conf", Enabled: true, Manager: "cron"},
		},
		firewall: contract.FirewallInfo{
			Backend: "iptables", Enabled: true,
			Rules: []any{
				fwRule("allow", "tcp", "22", "any"),
				fwRule("allow", "tcp", "80", "any"),
			},
		},
		metrics: contract.Metrics{
			UptimeSeconds: 432000, Load1: 0.15, Load5: 0.12, Load15: 0.1,
			CPUPercent: 5.5, CPUCount: 2,
			MemTotal: 1 * gib, MemAvailable: 700 * mib, MemUsed: 324 * mib, MemPercent: 31.64,
			SwapTotal: 0, SwapUsed: 0,
			NetRxBytes: 512 * mib, NetTxBytes: 128 * mib,
		},
	}
}

func rhelProfile() *profile {
	ifaces, routes, _, _ := linuxInterfaces("52:54:00:12:34:56", "10.0.2.18/24")
	return &profile{
		key:             "linux-rhel",
		identity:        linuxIdentity("rhel", "9.4", "rhel-mock", "5.14.0-427.el9.x86_64"),
		serviceManager:  "systemd",
		schedulerMgr:    "cron",
		firewallBackend: "firewalld",
		owners:          [2]string{"root", "root"},
		managers:        []contract.PackageManager{{Name: "dnf", Path: "/usr/bin/dnf"}},
		packages: map[string]contract.PackageInfo{
			"openssh-server": pkg("openssh-server", "8.7p1-38.el9", "dnf"),
			"nginx":          pkg("nginx", "1.20.1-16.el9", "dnf"),
			"firewalld":      pkg("firewalld", "1.2.10-1.el9", "dnf"),
			"NetworkManager": pkg("NetworkManager", "1.46.0-1.el9", "dnf"),
			"dnf":            pkg("dnf", "4.14.0-8.el9", "dnf"),
		},
		processes: []contract.ProcessInfo{
			proc(1, 0, "systemd", "root", "S", 0.1, 13*mib, "/usr/lib/systemd/systemd --switched-root --system --deserialize 31", "2024-01-01T00:00:00Z"),
			proc(880, 1, "NetworkManager", "root", "S", 0.1, 16*mib, "/usr/sbin/NetworkManager --no-daemon", "2024-01-01T00:00:02Z"),
			proc(940, 1, "firewalld", "root", "S", 0.2, 24*mib, "/usr/bin/python3 -s /usr/sbin/firewalld --nofork --nopid", "2024-01-01T00:00:02Z"),
			proc(1012, 1, "sshd", "root", "S", 0.0, 9*mib, "sshd: /usr/sbin/sshd -D [listener]", "2024-01-01T00:00:03Z"),
			proc(1120, 1, "nginx", "nginx", "S", 0.1, 13*mib, "nginx: master process /usr/sbin/nginx -g daemon off;", "2024-01-01T00:00:04Z"),
			proc(1130, 1120, "nginx", "nginx", "S", 0.2, 17*mib, "nginx: worker process", "2024-01-01T00:00:04Z"),
			proc(1500, 1, "nexpanel", "root", "S", 0.4, 23*mib, "/usr/local/bin/paneld --config /etc/nexpanel/config.yaml", "2024-01-01T00:00:06Z"),
			proc(1600, 1, "crond", "root", "S", 0.0, 4*mib, "/usr/sbin/crond -n", "2024-01-01T00:00:06Z"),
		},
		services: []contract.ServiceInfo{
			svc("sshd", "sshd", "running", true, "systemd", "OpenSSH server daemon"),
			svc("nginx", "nginx", "running", true, "systemd", "The nginx HTTP and reverse proxy server"),
			svc("firewalld", "firewalld", "running", true, "systemd", "firewalld - dynamic firewall daemon"),
			svc("NetworkManager", "NetworkManager", "running", true, "systemd", "Network Manager"),
			svc("crond", "crond", "running", true, "systemd", "Command Scheduler"),
		},
		interfaces: ifaces,
		routes:     routes,
		disks: []contract.DiskInfo{
			disk("/dev/sda1", "/", "xfs", 60*gib, 21*gib),
			disk("/dev/sdb1", "/var/lib/data", "xfs", 200*gib, 80*gib),
		},
		tasks: []contract.ScheduledTask{
			{ID: "dnf-makecache", Name: "dnf-makecache", Schedule: "0 5 * * *", Command: "dnf makecache", Enabled: true, Manager: "cron"},
			{ID: "logrotate", Name: "logrotate", Schedule: "15 3 * * *", Command: "/usr/sbin/logrotate /etc/logrotate.conf", Enabled: true, Manager: "cron"},
		},
		firewall: contract.FirewallInfo{
			Backend: "firewalld", Enabled: true,
			Rules: []any{
				fwRule("allow", "tcp", "22", "any"),
				fwRule("allow", "tcp", "443", "any"),
				fwRule("allow", "tcp", "8080", "any"),
			},
		},
		metrics: contract.Metrics{
			UptimeSeconds: 2592000, Load1: 1.2, Load5: 1.05, Load15: 0.98,
			CPUPercent: 35.0, CPUCount: 16,
			MemTotal: 32 * gib, MemAvailable: 18 * gib, MemUsed: 14 * gib, MemPercent: 43.75,
			SwapTotal: 8 * gib, SwapUsed: 1 * gib,
			NetRxBytes: 3 * gib, NetTxBytes: 700 * mib,
		},
	}
}

func windowsProfile() *profile {
	return &profile{
		key:             "windows",
		identity:        contract.OSIdentity{OS: "windows", Distro: "windows", Version: "2022", Arch: "amd64", Hostname: "WIN-MOCK", Kernel: "10.0.20348", IsAdmin: true},
		serviceManager:  "sc",
		schedulerMgr:    "schtasks",
		firewallBackend: "windows-firewall",
		owners:          [2]string{"Administrator", "Administrators"},
		managers:        []contract.PackageManager{{Name: "winget", Path: "/usr/bin/winget.exe"}},
		packages: map[string]contract.PackageInfo{
			"OpenSSH.OpenSSH":      pkg("OpenSSH.OpenSSH", "9.5.0.0", "winget"),
			"Git.Git":              pkg("Git.Git", "2.45.2", "winget"),
			"NexPanel.Core":        pkg("NexPanel.Core", "1.2.0", "winget"),
			"Microsoft.PowerShell": pkg("Microsoft.PowerShell", "7.4.2.0", "winget"),
		},
		processes: []contract.ProcessInfo{
			proc(4, 0, "System", "SYSTEM", "running", 0.0, 2*mib, "System", "2024-01-01T00:00:00Z"),
			proc(520, 4, "services.exe", "SYSTEM", "running", 0.0, 8*mib, `C:\Windows\System32\services.exe`, "2024-01-01T00:00:01Z"),
			proc(612, 520, "svchost.exe", "SYSTEM", "running", 0.2, 24*mib, `C:\Windows\System32\svchost.exe -k netsvcs -p`, "2024-01-01T00:00:02Z"),
			proc(900, 520, "sshd.exe", "SYSTEM", "running", 0.0, 12*mib, `C:\Program Files\OpenSSH\sshd.exe`, "2024-01-01T00:00:03Z"),
			proc(1400, 900, "nexpanel.exe", "SYSTEM", "running", 0.4, 28*mib, `C:\Program Files\NexPanel\nexpanel.exe --service`, "2024-01-01T00:00:05Z"),
		},
		services: []contract.ServiceInfo{
			svc("WinRM", "Windows Remote Management", "running", true, "sc", "Windows Remote Management (WS-Management)"),
			svc("Spooler", "Print Spooler", "running", true, "sc", "This service spools print jobs"),
			svc("NexPanel", "NexPanel Core Service", "running", true, "sc", "NexPanel management panel service"),
			svc("W32Time", "Windows Time", "stopped", false, "sc", "Maintains date and time synchronization"),
		},
		interfaces: []contract.InterfaceInfo{
			{Name: "Loopback Pseudo-Interface 1", Up: true, MTU: 65536, Addresses: []string{"127.0.0.1/8", "::1/128"}, RxBytes: 512 * kib, TxBytes: 512 * kib},
			{Name: "Ethernet", MAC: "00:15:5d:01:02:03", Up: true, MTU: 1500, Addresses: []string{"192.168.56.10/24", "fe80::215:5dff:fe01:203/64"}, RxBytes: 2 * gib, TxBytes: 500 * mib},
		},
		routes: []contract.RouteInfo{
			{Destination: "0.0.0.0/0", Gateway: "192.168.56.1", Interface: "Ethernet", Metric: 25},
			{Destination: "192.168.56.0/24", Interface: "Ethernet", Metric: 25},
		},
		disks: []contract.DiskInfo{
			{Device: "C:", MountPoint: `C:\`, Filesystem: "NTFS", Total: 120 * gib, Used: 55 * gib, Available: 65 * gib, UsedPct: 45.83},
			{Device: "D:", MountPoint: `D:\`, Filesystem: "NTFS", Total: 500 * gib, Used: 120 * gib, Available: 380 * gib, UsedPct: 24.0},
		},
		tasks: []contract.ScheduledTask{
			{ID: "NexPanelBackup", Name: "NexPanel Backup", Schedule: "daily 02:00", Command: `C:\Program Files\NexPanel\nexpanel.exe backup`, Enabled: true, Manager: "schtasks"},
			{ID: "WindowsUpdate", Name: "Windows Update", Schedule: "daily 03:00", Command: "usoclient StartScan", Enabled: true, Manager: "schtasks"},
		},
		firewall: contract.FirewallInfo{
			Backend: "windows-firewall", Enabled: true,
			Rules: []any{
				fwRule("allow", "tcp", "3389", "any"),
				fwRule("allow", "tcp", "22", "any"),
				fwRule("deny", "tcp", "445", "any"),
			},
		},
		metrics: contract.Metrics{
			UptimeSeconds: 518400, Load1: 0.6, Load5: 0.55, Load15: 0.5,
			CPUPercent: 18.5, CPUCount: 8,
			MemTotal: 16 * gib, MemAvailable: 6 * gib, MemUsed: 10 * gib, MemPercent: 62.5,
			SwapTotal: 4 * gib, SwapUsed: 512 * mib,
			NetRxBytes: 2 * gib, NetTxBytes: 500 * mib,
		},
	}
}
