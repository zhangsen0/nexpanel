package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/config"
)

type uninstallOptions struct {
	yes        bool
	configPath string
	keepData   bool
}

func uninstallUsage(fs *flag.FlagSet) {
	fmt.Fprintf(fs.Output(), "Usage: paneld uninstall [--yes] [--config PATH] [--keep-data]\n\n")
	fmt.Fprintln(fs.Output(), "Completely uninstall NexPanel: stop and remove the service, binaries, config, TLS, data, logs and firewall rules.")
	fmt.Fprintln(fs.Output(), "  --yes           skip the interactive confirmation")
	fmt.Fprintln(fs.Output(), "  --config PATH   paneld.json path (default platform path)")
	fmt.Fprintln(fs.Output(), "  --keep-data     keep the data directory (plugins, users, settings)")
}

func runUninstall(args []string) error {
	if runtime.GOOS == "windows" {
		return fmt.Errorf("paneld uninstall currently supports Linux only; on Windows stop and remove the NexPanel service and directories manually")
	}
	opts := uninstallOptions{}
	fs := flag.NewFlagSet("paneld uninstall", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.BoolVar(&opts.yes, "yes", false, "skip confirmation")
	fs.BoolVar(&opts.yes, "y", false, "skip confirmation")
	fs.StringVar(&opts.configPath, "config", "", "path to paneld.json")
	fs.BoolVar(&opts.keepData, "keep-data", false, "keep the data directory")
	fs.Usage = func() { uninstallUsage(fs) }
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfgPath := opts.configPath
	if cfgPath == "" {
		cfgPath = "/etc/nexpanel/paneld.json"
	}
	cfg, _, err := config.Load(cfgPath)
	if err != nil {
		cfg = config.Config{}
	}
	targets := uninstallTargets(cfgPath, cfg.DataDir, cfg.LogDir, opts.keepData)
	if !opts.yes {
		fmt.Println("即将完全卸载 NexPanel，将停止并删除服务、程序，并删除以下目录/文件：")
		for _, p := range targets {
			fmt.Println("  - " + p)
		}
		fmt.Println("    - 面板管理的防火墙端口 7800/tcp（如存在）")
		fmt.Print("此操作不可恢复。请输入 yes 确认：")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if strings.ToLower(strings.TrimSpace(line)) != "yes" {
			return fmt.Errorf("已取消卸载（需要输入 yes 或使用 --yes）")
		}
	}
	if err := stopAndDisablePanelServices(); err != nil {
		fmt.Fprintln(os.Stderr, "warning: 停止/禁用服务时出现问题："+err.Error())
	}
	var failed []string
	for _, p := range targets {
		if p == "" {
			continue
		}
		if err := os.RemoveAll(p); err != nil {
			failed = append(failed, p+": "+err.Error())
		}
	}
	removePanelFirewallRules()
	reloadServiceManager()
	if len(failed) > 0 {
		return fmt.Errorf("部分路径删除失败：%s", strings.Join(failed, "; "))
	}
	for _, p := range targets {
		if _, err := os.Lstat(p); err == nil {
			failed = append(failed, p)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("卸载后仍存在残留路径：%s", strings.Join(failed, ", "))
	}
	fmt.Println("NexPanel 已完全卸载。")
	return nil
}

func uninstallTargets(configPath, dataDir, logDir string, keepData bool) []string {
	paths := []string{
		"/usr/local/bin/paneld",
		"/etc/systemd/system/nexpanel.service",
		"/etc/systemd/system/nexpanel.service.d",
		"/etc/init.d/nexpanel",
		"/run/nexpanel.pid",
		"/root/nexpanel-initial-admin.txt",
		"/etc/nexpanel",
	}
	if configPath != "" && configPath != "/etc/nexpanel/paneld.json" {
		paths = append(paths, configPath)
	}
	if dataDir == "" {
		dataDir = "/var/lib/nexpanel"
	}
	if logDir == "" {
		logDir = "/var/log/nexpanel"
	}
	if !keepData && dataDir != "/" && dataDir != "." {
		paths = append(paths, dataDir)
	}
	if logDir != "/" && logDir != "." {
		paths = append(paths, logDir)
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		clean := filepath.Clean(p)
		if clean == "/" || clean == "." || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	return out
}

func runQuiet(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	return cmd.Run()
}

func haveSystemd() bool {
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return false
	}
	_, err := exec.LookPath("systemctl")
	return err == nil
}

func stopAndDisablePanelServices() error {
	if haveSystemd() {
		_ = runQuiet("systemctl", "disable", "--now", "nexpanel")
		return nil
	}
	if _, err := exec.LookPath("rc-service"); err == nil {
		_ = runQuiet("rc-service", "nexpanel", "stop")
	}
	if _, err := exec.LookPath("rc-update"); err == nil {
		_ = runQuiet("rc-update", "del", "nexpanel", "default")
	}
	return nil
}

func reloadServiceManager() {
	if haveSystemd() {
		_ = runQuiet("systemctl", "daemon-reload")
		_ = runQuiet("systemctl", "reset-failed", "nexpanel")
	}
}

func removePanelFirewallRules() {
	if path, err := exec.LookPath("firewall-cmd"); err == nil && path != "" {
		if runQuiet("firewall-cmd", "--state") == nil {
			_ = runQuiet("firewall-cmd", "--permanent", "--remove-port=7800/tcp")
			_ = runQuiet("firewall-cmd", "--reload")
		}
	}
	if path, err := exec.LookPath("ufw"); err == nil && path != "" {
		_ = runQuiet("ufw", "delete", "allow", "7800/tcp")
	}
}
