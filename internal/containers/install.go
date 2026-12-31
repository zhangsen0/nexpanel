package containers

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

const (
	dockerInstallTimeout  = 300 * time.Second
	serviceRestartTimeout = 60 * time.Second
	installerDownloadMax  = 700 << 20 // 700 MiB safety bound for installers
)

//go:embed ca_bundle.crt
var embeddedCABundle []byte

// newInstallHTTPClient returns an HTTP client that trusts both the operating
// system's CA store and the embedded Mozilla bundle. Minimal containers and
// server images often ship without ca-certificates, which would otherwise make
// the Docker static-binary fallback fail TLS verification.
func newInstallHTTPClient(timeout time.Duration) *http.Client {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	pool.AppendCertsFromPEM(embeddedCABundle)
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return &http.Client{Timeout: timeout, Transport: tr}
}

var defaultDockerMirrors = []string{
	"https://docker.m.daocloud.io",
	"https://docker.1ms.run",
	"https://docker.1panel.live",
}

func dockerMirrorURL(raw string) string {
	m := strings.TrimSpace(raw)
	if strings.HasPrefix(m, "http://") || strings.HasPrefix(m, "https://") {
		return m
	}
	return "https://" + m
}

func dockerMirrorList(raw []string) []string {
	out := make([]string, 0, len(raw))
	for _, m := range raw {
		if strings.TrimSpace(m) == "" {
			continue
		}
		out = append(out, dockerMirrorURL(m))
	}
	return out
}

type osRelease struct {
	ID      string
	IDLike  string
	Version string
}

type packageManager struct {
	name string
	path string
}

type installStep struct {
	Name   string `json:"name"`
	Detail string `json:"detail,omitempty"`
	OK     bool   `json:"ok"`
}

func (s *Service) hostPath(p string) string {
	if s.root == "" {
		return p
	}
	return filepath.Join(s.root, strings.TrimPrefix(strings.ReplaceAll(p, "\\", "/"), "/"))
}

func dockerDaemonConfigPath() string {
	if runtime.GOOS == "windows" {
		pd := os.Getenv("ProgramData")
		if pd == "" {
			pd = `C:\ProgramData`
		}
		return filepath.Join(pd, "Docker", "config", "daemon.json")
	}
	return "/etc/docker/daemon.json"
}

func (s *Service) dockerDaemonPath() string {
	if s.root != "" {
		if runtime.GOOS == "windows" {
			rel := filepath.Join("ProgramData", "Docker", "config", "daemon.json")
			return filepath.Join(s.root, rel)
		}
		return filepath.Join(s.root, "etc/docker/daemon.json")
	}
	return dockerDaemonConfigPath()
}

func (s *Service) detectRuntimeNamed(name string) (runtimeInfo, bool) {
	if p, ok := s.findExecutable(name); ok {
		return runtimeInfo{name: name, path: p}, true
	}
	return runtimeInfo{}, false
}

func (s *Service) findTool(name string) (string, bool) {
	return s.findExecutable(name)
}

func (s *Service) detectPackageManager() (packageManager, bool) {
	for _, name := range []string{"apt-get", "dnf", "yum", "zypper", "pacman", "apk", "emerge", "xbps-install", "eopkg"} {
		if p, ok := s.findTool(name); ok {
			return packageManager{name: name, path: p}, true
		}
	}
	return packageManager{}, false
}

func (s *Service) readOSRelease() osRelease {
	p := "/etc/os-release"
	if s.root != "" {
		p = filepath.Join(s.root, "etc/os-release")
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return osRelease{}
	}
	out := osRelease{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		val = strings.Trim(strings.TrimSpace(val), "\"'")
		switch strings.TrimSpace(key) {
		case "ID":
			out.ID = strings.ToLower(val)
		case "ID_LIKE":
			out.IDLike = strings.ToLower(val)
		case "VERSION_ID":
			out.Version = val
		}
	}
	return out
}

func (s *Service) dockerRepoContent(osr osRelease) string {
	distro := "centos"
	idLike := osr.ID + " " + osr.IDLike
	switch {
	case osr.ID == "fedora":
		distro = "fedora"
	case osr.ID == "centos" || osr.ID == "rhel" || osr.ID == "rocky" || osr.ID == "almalinux" ||
		osr.ID == "oracle" || osr.ID == "ol" || osr.ID == "anolis" || osr.ID == "openeuler" || osr.ID == "euleros":
		distro = "centos"
	case strings.Contains(idLike, "centos") || strings.Contains(idLike, "rhel"):
		distro = "centos"
	case strings.Contains(idLike, "fedora"):
		distro = "fedora"
	}
	// Docker CE publishes centos and fedora repositories. For RHEL-family
	// derivatives without an official Docker repository, use the matching
	// CentOS major repository; version IDs like "9.4" are normalized to the
	// major release via the stable repo variable when possible.
	base := "https://mirrors.aliyun.com/docker-ce/linux/" + distro
	return "[docker-ce-stable]\n" +
		"name=Docker CE Stable - $basearch\n" +
		"baseurl=" + base + "/$releasever/$basearch/stable\n" +
		"enabled=1\n" +
		"gpgcheck=1\n" +
		"gpgkey=" + base + "/gpg\n"
}

func (s *Service) writeDockerRepo(osr osRelease) (string, *errs.Error) {
	path := filepath.Join(s.root, "etc/yum.repos.d/docker-ce.repo")
	if s.root == "" {
		path = "/etc/yum.repos.d/docker-ce.repo"
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return path, errs.New(errs.OSOperationFailed, "无法创建 Docker 仓库目录")
	}
	if err := os.WriteFile(path, []byte(s.dockerRepoContent(osr)), 0o644); err != nil {
		return path, errs.New(errs.OSOperationFailed, "无法写入 Docker CE 仓库配置")
	}
	return path, nil
}

func (s *Service) runInstallStep(ctx context.Context, steps *[]installStep, tool, operation, label string, timeout time.Duration, argv []string, extraEnv []string) (bool, string) {
	env := runtimeEnvironment()
	env = append(env, extraEnv...)
	rt := runtimeInfo{name: tool, path: ""}
	if filepath.IsAbs(tool) {
		// Internal callers may pass an already-resolved absolute tool path.
		rt.name = strings.ToLower(filepath.Base(tool))
		rt.path = tool
	} else if p, ok := s.findTool(tool); ok {
		rt.path = p
	}
	if rt.path == "" {
		*steps = append(*steps, installStep{Name: label, OK: false, Detail: "未找到命令"})
		return false, "未找到命令 " + tool
	}
	if timeout <= 0 || timeout > dockerInstallTimeout {
		timeout = dockerInstallTimeout
	}
	_, e := s.executeEnv(ctx, rt, operation, timeout, env, argv, true)
	if e != nil {
		detail := "执行失败"
		if e.Code == errs.TaskTimeout {
			detail = "执行超时"
		} else if e.Code == errs.TaskCancelled {
			detail = "已取消"
		} else if e.NativeCode != nil {
			detail = "退出码 " + strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(fmt.Sprint(e.NativeCode), "\n", ""), "\"", ""))
		}
		*steps = append(*steps, installStep{Name: label, OK: false, Detail: detail})
		return false, label + "失败（" + detail + "）"
	}
	*steps = append(*steps, installStep{Name: label, OK: true})
	return true, ""
}

func (s *Service) dockerVersion(ctx context.Context, path string) string {
	rt := runtimeInfo{name: "docker", path: path}
	res, e := s.execute(ctx, rt, "version", 30*time.Second, []string{"--version"}, false)
	if e != nil {
		return ""
	}
	m := versionPattern.FindSubmatch(res.stdout)
	if len(m) == 2 {
		return string(m[1])
	}
	return ""
}

func (s *Service) serviceTool() (name, path string, ok bool) {
	for _, name := range []string{"systemctl", "service", "rc-service", "sv", "sc.exe"} {
		if p, found := s.findTool(name); found {
			return name, p, true
		}
	}
	return "", "", false
}

func (s *Service) dockerDesktopExe() string {
	if runtime.GOOS != "windows" {
		return ""
	}
	candidates := []string{}
	for _, key := range []string{"ProgramFiles", "ProgramW6432"} {
		if pf := os.Getenv(key); pf != "" {
			candidates = append(candidates, filepath.Join(pf, "Docker", "Docker", "Docker Desktop.exe"))
		}
	}
	candidates = append(candidates, `C:\Program Files\Docker\Docker\Docker Desktop.exe`)
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

func (s *Service) dockerInfoReady(ctx context.Context) bool {
	rt, ok := s.detectRuntimeNamed("docker")
	if !ok {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	_, e := s.execute(probeCtx, rt, "info", 8*time.Second, []string{"info"}, false)
	return e == nil
}

func (s *Service) waitDockerReady(ctx context.Context, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if s.dockerInfoReady(ctx) {
			return true
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(2 * time.Second):
		}
	}
}

func (s *Service) startDockerService(ctx context.Context, steps *[]installStep) (bool, string) {
	if runtime.GOOS == "windows" {
		return s.startDockerDesktop(ctx, steps)
	}
	tool, path, ok := s.serviceTool()
	if !ok {
		*steps = append(*steps, installStep{Name: "启动 Docker 服务", OK: false, Detail: "未找到 systemctl/service/rc-service/sv"})
		return false, "未找到可用的服务管理命令"
	}
	var argv []string
	switch tool {
	case "systemctl":
		argv = []string{"enable", "--now", "docker"}
	case "service":
		argv = []string{"docker", "start"}
	case "rc-service":
		if p, found := s.findTool("rc-update"); found {
			_, _ = s.runInstallStep(ctx, steps, p, "service", "设置 Docker 开机自启（rc-update）", serviceRestartTimeout, []string{"add", "docker", "default"}, nil)
		}
		argv = []string{"docker", "start"}
	case "sv":
		argv = []string{"start", "docker"}
	}
	okStep, msg := s.runInstallStep(ctx, steps, path, "service", "启动 Docker 服务", serviceRestartTimeout+60*time.Second, argv, nil)
	if okStep {
		return true, ""
	}
	// systemd may refuse to start after repeated restarts ("start-limit-hit").
	// Clear the failed state once and retry before falling back.
	if tool == "systemctl" {
		_, _ = s.runInstallStep(ctx, steps, path, "service", "清理 Docker 服务失败计数", serviceRestartTimeout, []string{"reset-failed", "docker"}, nil)
		if retryOK, _ := s.runInstallStep(ctx, steps, path, "service", "重新启动 Docker 服务", serviceRestartTimeout+60*time.Second, []string{"enable", "--now", "docker"}, nil); retryOK {
			return true, ""
		}
	}
	// Fall back across available service managers (for example systemd present
	// but not PID 1 inside a container/older distro).
	for _, fb := range []struct {
		tool  string
		argv  []string
		label string
	}{
		{"service", []string{"docker", "start"}, "回退启动 Docker 服务（service docker start）"},
		{"rc-service", []string{"docker", "start"}, "回退启动 Docker 服务（rc-service docker start）"},
		{"sv", []string{"start", "docker"}, "回退启动 Docker 服务（sv start docker）"},
	} {
		if fb.tool == tool {
			continue
		}
		if p, found := s.findTool(fb.tool); found {
			if ok2, _ := s.runInstallStep(ctx, steps, p, "service", fb.label, serviceRestartTimeout, fb.argv, nil); ok2 {
				return true, ""
			}
		}
	}
	return false, msg
}

func (s *Service) startDockerDesktop(ctx context.Context, steps *[]installStep) (bool, string) {
	// Try the Docker Desktop backend service first.
	if p, ok := s.findTool("sc.exe"); ok {
		_, _ = s.runInstallStep(ctx, steps, p, "service", "启动 Docker Desktop 服务（com.docker.service）", serviceRestartTimeout, []string{"start", "com.docker.service"}, nil)
	}
	exe := s.dockerDesktopExe()
	if exe != "" {
		cmd := exec.Command(exe)
		cmd.Env = runtimeEnvironment()
		cmd.Dir = toolWorkDir()
		if err := cmd.Start(); err == nil {
			_ = cmd.Process.Release()
			*steps = append(*steps, installStep{Name: "启动 Docker Desktop", Detail: exe, OK: true})
		} else {
			*steps = append(*steps, installStep{Name: "启动 Docker Desktop", Detail: "启动命令失败", OK: false})
		}
	} else {
		*steps = append(*steps, installStep{Name: "启动 Docker Desktop", Detail: "未找到 Docker Desktop.exe", OK: false})
	}
	if s.waitDockerReady(ctx, 120*time.Second) {
		return true, ""
	}
	return false, "Docker Desktop 已安装但引擎尚未就绪；请登录 Windows 桌面并启动 Docker Desktop（首次可能需要启用 WSL2 或重启系统）"
}

func (s *Service) ensureDefaultDockerMirrors() (bool, *errs.Error) {
	path := s.dockerDaemonPath()
	data, err := os.ReadFile(path)
	if err == nil && len(strings.TrimSpace(string(data))) > 0 {
		var cfg map[string]any
		if err := json.Unmarshal(data, &cfg); err != nil {
			return false, nil
		}
		if _, ok := cfg["registry-mirrors"]; ok {
			return false, nil
		}
		cfg["registry-mirrors"] = defaultDockerMirrors
		return true, writeJSONFile(path, cfg)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, errs.New(errs.OSOperationFailed, "无法读取 Docker 配置")
	}
	return true, writeJSONFile(path, map[string]any{"registry-mirrors": defaultDockerMirrors})
}

func writeJSONFile(path string, cfg map[string]any) *errs.Error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return errs.New(errs.OSOperationFailed, "无法创建 Docker 配置目录")
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return errs.New(errs.OSOperationFailed, "无法生成 Docker 配置")
	}
	data = append(data, '\n')
	tmp := path + ".nexpanel.tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return errs.New(errs.OSOperationFailed, "无法写入 Docker 配置")
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return errs.New(errs.OSOperationFailed, "无法保存 Docker 配置")
	}
	return nil
}

func (s *Service) opRuntimeInstall(ctx context.Context, args map[string]any) (any, *errs.Error) {
	if err := allowArgs("runtime_install", args, "runtime"); err != nil {
		return nil, err
	}
	name := "docker"
	if v, ok := args["runtime"].(string); ok && strings.TrimSpace(v) != "" {
		name = strings.ToLower(strings.TrimSpace(v))
	}
	if name != "docker" && name != "podman" {
		return nil, errs.Invalid("runtime 只支持 docker 或 podman")
	}
	if rt, ok := s.detectRuntimeNamed(name); ok {
		result := map[string]any{
			"ok": true, "runtime": name, "path": rt.path,
			"installed": true, "already_installed": true,
			"message": name + " 已安装",
		}
		if name == "docker" {
			result["version"] = s.dockerVersion(ctx, rt.path)
		}
		return result, nil
	}
	if runtime.GOOS == "windows" {
		if name != "docker" {
			return map[string]any{"ok": false, "runtime": name, "error": "Windows 上当前仅支持安装 Docker Desktop", "steps": []installStep{}}, nil
		}
		return s.installDockerWindows(ctx), nil
	}
	if runtime.GOOS != "linux" {
		return map[string]any{"ok": false, "runtime": name, "error": "当前系统不受支持，请在 Linux 或 Windows 上使用", "steps": []installStep{}}, nil
	}
	steps := make([]installStep, 0, 8)
	result := s.installDockerLinux(ctx, name, &steps)
	result["steps"] = steps
	return result, nil
}

func (s *Service) installDockerLinux(ctx context.Context, name string, steps *[]installStep) map[string]any {
	fail := func(msg string) map[string]any {
		return map[string]any{"ok": false, "runtime": name, "error": msg}
	}
	mgr, hasMgr := s.detectPackageManager()
	osr := s.readOSRelease()
	triedPackageManager := false
	packaged := false
	var pkgErr string

	if hasMgr {
		triedPackageManager = true
		ok, msg := s.installWithPackageManager(ctx, mgr, name, osr, steps)
		if ok {
			// Some distributions have a package that exits successfully but does
			// not expose the expected CLI (broken/empty package, unusual layout).
			// Only accept the package-manager result when the binary is usable;
			// otherwise continue with the static binary fallback for Docker.
			if _, found := s.detectRuntimeNamed(name); found {
				packaged = true
			} else {
				pkgErr = "包管理器安装命令已完成，但未检测到 " + name + " 可执行文件"
			}
		} else {
			pkgErr = msg
		}
	}
	if !packaged && name == "docker" {
		// Universal fallback: download official Docker static binaries. This
		// covers distributions without a supported package manager/repository.
		ok, msg := s.installDockerStatic(ctx, steps)
		if ok {
			packaged = true
		} else if pkgErr != "" {
			pkgErr = pkgErr + "；静态二进制回退也失败：" + msg
		} else {
			pkgErr = "静态二进制回退失败：" + msg
		}
	}
	if !packaged {
		if !hasMgr && name != "docker" {
			pkgErr = "未找到受支持的包管理器（apt-get/dnf/yum/zypper/pacman/apk/emerge/xbps-install/eopkg）"
		}
		if pkgErr == "" {
			pkgErr = "未找到受支持的包管理器"
		}
		return fail(pkgErr)
	}
	rt, found := s.detectRuntimeNamed(name)
	if !found {
		return fail("安装命令已完成，但未检测到 " + name + " 可执行文件")
	}
	if name == "docker" {
		if _, e := s.ensureDefaultDockerMirrors(); e != nil {
			*steps = append(*steps, installStep{Name: "写入默认 Docker 镜像加速源", OK: false, Detail: e.Message})
		} else {
			*steps = append(*steps, installStep{Name: "配置默认 Docker 镜像加速源", Detail: s.dockerDaemonPath(), OK: true})
		}
	}
	serviceStarted := true
	warning := ""
	if name == "docker" {
		var svcMsg string
		serviceStarted, svcMsg = s.startDockerService(ctx, steps)
		if !serviceStarted {
			warning = "Docker 已安装，但服务未能自动启动：" + svcMsg + "。请在「系统管理 → 服务管理」或终端中启动 docker 服务。"
		} else if !s.waitDockerReady(ctx, 20*time.Second) {
			warning = "Docker 服务已启动命令返回成功，但 Docker 引擎暂未就绪，请稍后重试或检查 docker 服务日志。"
		}
	}
	result := map[string]any{
		"ok": true, "runtime": name, "path": rt.path,
		"installed": true, "already_installed": false,
		"service_started": serviceStarted,
		"message":         name + " 安装完成",
	}
	if name == "docker" {
		result["version"] = s.dockerVersion(ctx, rt.path)
		result["mirrors_path"] = s.dockerDaemonPath()
	}
	if warning != "" {
		result["warning"] = warning
	}
	if mgr.name != "" {
		result["package_manager"] = mgr.name
	}
	_ = triedPackageManager
	return result
}

func (s *Service) installWithPackageManager(ctx context.Context, mgr packageManager, name string, osr osRelease, steps *[]installStep) (bool, string) {
	pkgName := "docker"
	if name == "podman" {
		pkgName = "podman"
	}
	switch mgr.name {
	case "apt-get":
		// Best-effort index refresh; continue even if it fails (offline cache).
		if ok, _ := s.runInstallStep(ctx, steps, mgr.path, "install", "刷新软件包索引（apt-get update）", 150*time.Second, []string{"update"}, []string{"DEBIAN_FRONTEND=noninteractive"}); !ok {
			// non-fatal
		}
		pkgs := []string{pkgName}
		if name == "docker" {
			// Debian 13 ships docker-cli as a Recommends of docker.io; when we
			// install with --no-install-recommends we must request it explicitly
			// or the package succeeds without /usr/bin/docker.
			pkgs = []string{"docker.io docker-cli", "docker.io", "docker-ce", "docker"}
		}
		return s.tryInstallPackages(ctx, steps, mgr, pkgs, 240*time.Second, []string{"DEBIAN_FRONTEND=noninteractive"})
	case "dnf", "yum":
		if name == "docker" {
			repoPath, e := s.writeDockerRepo(osr)
			if e == nil {
				*steps = append(*steps, installStep{Name: "写入 Docker CE 仓库配置", Detail: repoPath, OK: true})
				if ok, msg := s.tryInstallPackages(ctx, steps, mgr, []string{"docker-ce docker-ce-cli containerd.io docker-compose-plugin"}, 240*time.Second, nil); ok {
					return true, ""
				} else if strings.Contains(msg, "执行超时") {
					// A repository timeout means further dnf/yum candidates would
					// each wait for the same slow repos; go straight to the static
					// binary fallback instead of delaying for many more minutes.
					return false, msg
				} else {
					// Fall through to distribution packages (e.g. Fedora moby-engine/docker).
					_ = msg
				}
			} else {
				*steps = append(*steps, installStep{Name: "写入 Docker CE 仓库配置", OK: false, Detail: e.Message})
			}
			return s.tryInstallPackages(ctx, steps, mgr, []string{"docker", "moby-engine", "podman-docker"}, 180*time.Second, nil)
		}
		return s.tryInstallPackages(ctx, steps, mgr, []string{"podman"}, 180*time.Second, nil)
	case "zypper":
		if name == "docker" {
			return s.tryInstallPackages(ctx, steps, mgr, []string{"docker"}, 240*time.Second, nil)
		}
		return s.tryInstallPackages(ctx, steps, mgr, []string{"podman"}, 180*time.Second, nil)
	case "pacman":
		if ok, _ := s.runInstallStep(ctx, steps, mgr.path, "install", "刷新软件包索引（pacman -Sy）", 150*time.Second, []string{"-Sy", "--noconfirm"}, nil); !ok {
			// continue with -Sy install below
		}
		return s.tryInstallPackages(ctx, steps, mgr, []string{pkgName}, 240*time.Second, nil)
	case "apk":
		return s.tryInstallPackages(ctx, steps, mgr, []string{pkgName}, 240*time.Second, nil)
	case "emerge":
		p := "app-containers/docker"
		if name == "podman" {
			p = "app-containers/podman"
		}
		return s.tryInstallPackages(ctx, steps, mgr, []string{p}, 300*time.Second, nil)
	case "xbps-install":
		return s.tryInstallPackages(ctx, steps, mgr, []string{pkgName}, 240*time.Second, nil)
	case "eopkg":
		return s.tryInstallPackages(ctx, steps, mgr, []string{pkgName}, 240*time.Second, nil)
	}
	return false, "暂不支持当前包管理器"
}

func (s *Service) tryInstallPackages(ctx context.Context, steps *[]installStep, mgr packageManager, candidates []string, timeout time.Duration, extraEnv []string) (bool, string) {
	lastMsg := ""
	for _, spec := range candidates {
		// A candidate may be a space-separated package set (e.g. docker-ce ...).
		pkgs := strings.Fields(spec)
		if len(pkgs) == 0 {
			continue
		}
		var argv []string
		label := "安装 " + spec
		switch mgr.name {
		case "apt-get":
			argv = append([]string{"install", "-y", "--no-install-recommends"}, pkgs...)
		case "dnf", "yum":
			argv = append([]string{"install", "-y"}, pkgs...)
		case "zypper":
			argv = append([]string{"--non-interactive", "install"}, pkgs...)
		case "pacman":
			argv = append([]string{"-S", "--noconfirm"}, pkgs...)
		case "apk":
			argv = append([]string{"add", "--no-cache"}, pkgs...)
		case "emerge":
			argv = append([]string{"--ask=n", "--quiet"}, pkgs...)
		case "xbps-install":
			argv = append([]string{"-Sy", "-y"}, pkgs...)
		case "eopkg":
			argv = append([]string{"install", "-y"}, pkgs...)
		}
		if ok, msg := s.runInstallStep(ctx, steps, mgr.path, "install", label, timeout, argv, extraEnv); ok {
			return true, ""
		} else {
			lastMsg = msg
		}
	}
	return false, lastMsg
}

// ---- Docker static binary fallback ----

var staticVersionRE = regexp.MustCompile(`docker-([0-9]+\.[0-9]+\.[0-9]+)\.tgz`)

func dockerArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x86_64"
	case "arm64":
		return "aarch64"
	case "arm":
		return "armv7l"
	case "ppc64le":
		return "ppc64le"
	case "s390x":
		return "s390x"
	case "riscv64":
		return "riscv64"
	}
	return runtime.GOARCH
}

func (s *Service) httpGetFile(ctx context.Context, url, dest string, timeout time.Duration) (int64, string) {
	hc := newInstallHTTPClient(timeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, "无法创建下载请求"
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, "网络请求失败"
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Sprintf("下载失败（HTTP %d）", resp.StatusCode)
	}
	f, err := os.Create(dest)
	if err != nil {
		return 0, "无法创建临时文件"
	}
	defer f.Close()
	n, err := io.Copy(f, io.LimitReader(resp.Body, installerDownloadMax+1))
	if err != nil {
		return n, "下载中断"
	}
	if n > installerDownloadMax {
		return n, "下载文件超过大小限制"
	}
	return n, ""
}

func fetchString(ctx context.Context, url string, timeout time.Duration) (string, string) {
	hc := newInstallHTTPClient(timeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", "无法创建请求"
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", "网络请求失败"
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", "读取响应失败"
	}
	return string(data), ""
}

func versionLess(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < 3; i++ {
		var ai, bi int
		if i < len(pa) {
			ai, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			bi, _ = strconv.Atoi(pb[i])
		}
		if ai != bi {
			return ai < bi
		}
	}
	return a < b
}

func (s *Service) installDockerStatic(ctx context.Context, steps *[]installStep) (bool, string) {
	if runtime.GOOS != "linux" {
		return false, "静态二进制回退仅支持 Linux"
	}
	arch := dockerArch()
	indexURL := "https://mirrors.aliyun.com/docker-ce/linux/static/stable/" + arch + "/"
	index, errMsg := fetchString(ctx, indexURL, 30*time.Second)
	if errMsg != "" {
		return false, "无法获取静态二进制列表：" + errMsg
	}
	matches := staticVersionRE.FindAllStringSubmatch(index, -1)
	versions := make([]string, 0, len(matches))
	seen := map[string]bool{}
	for _, m := range matches {
		if len(m) == 2 && !seen[m[1]] {
			seen[m[1]] = true
			versions = append(versions, m[1])
		}
	}
	if len(versions) == 0 {
		return false, "镜像站未找到可用的 Docker 静态二进制"
	}
	sort.Slice(versions, func(i, j int) bool { return versionLess(versions[i], versions[j]) })
	ver := versions[len(versions)-1]
	url := indexURL + "docker-" + ver + ".tgz"
	tmpDir, err := os.MkdirTemp("", "nexpanel-docker-")
	if err != nil {
		return false, "无法创建临时目录"
	}
	defer os.RemoveAll(tmpDir)
	tgz := filepath.Join(tmpDir, "docker.tgz")
	*steps = append(*steps, installStep{Name: "下载 Docker 静态二进制", Detail: "v" + ver + " (" + arch + ")", OK: true})
	if _, msg := s.httpGetFile(ctx, url, tgz, 300*time.Second); msg != "" {
		*steps = append(*steps, installStep{Name: "下载 Docker 静态二进制", OK: false, Detail: msg})
		return false, msg
	}
	binDir := "/usr/local/bin"
	if s.root != "" {
		binDir = filepath.Join(s.root, "usr/local/bin")
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		*steps = append(*steps, installStep{Name: "解压 Docker 静态二进制", OK: false, Detail: "无法创建目录"})
		return false, "无法创建 /usr/local/bin"
	}
	if err := extractDockerTarball(tgz, binDir); err != nil {
		*steps = append(*steps, installStep{Name: "解压 Docker 静态二进制", OK: false, Detail: err.Error()})
		return false, "解压静态二进制失败"
	}
	*steps = append(*steps, installStep{Name: "解压 Docker 静态二进制", Detail: binDir, OK: true})
	if s.root == "" {
		if ok, errMsg := writeSystemdUnitFiles("/etc/systemd/system"); ok {
			*steps = append(*steps, installStep{Name: "写入 Docker systemd 服务", OK: true})
			if tool, toolPath, ok := s.serviceTool(); ok && tool == "systemctl" {
				_, _ = s.runInstallStep(ctx, steps, toolPath, "service", "重新加载 systemd 配置", 60*time.Second, []string{"daemon-reload"}, nil)
			}
		} else {
			*steps = append(*steps, installStep{Name: "写入 Docker systemd 服务", OK: false, Detail: errMsg})
		}
	}
	return true, ""
}

func extractDockerTarball(tgz, binDir string) error {
	f, err := os.Open(tgz)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	found := 0
	allowed := map[string]bool{
		"docker": true, "dockerd": true, "containerd": true, "containerd-shim": true,
		"containerd-shim-runc-v2": true, "ctr": true, "runc": true, "docker-init": true,
		"docker-proxy": true, "docker-compose": true,
	}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		base := filepath.Base(hdr.Name)
		if !allowed[base] {
			continue
		}
		if strings.Contains(hdr.Name, "..") {
			continue
		}
		dst := filepath.Join(binDir, base)
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, io.LimitReader(tr, 256<<20)); err != nil {
			out.Close()
			return err
		}
		out.Close()
		found++
	}
	if found == 0 {
		return errors.New("压缩包内未找到 Docker 可执行文件")
	}
	return nil
}

func writeSystemdUnitFiles(dir string) (bool, string) {
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return false, "当前系统未使用 systemd"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, "无法创建目录"
	}
	containerdUnit := `[Unit]
Description=containerd container runtime
Documentation=https://containerd.io
After=network.target local-fs.target

[Service]
ExecStartPre=-/sbin/modprobe overlay
ExecStart=/usr/local/bin/containerd
Type=notify
Delegate=yes
KillMode=process
Restart=always
RestartSec=5
LimitNPROC=infinity
LimitCORE=infinity
LimitNOFILE=infinity
TasksMax=infinity
OOMScoreAdjust=-999

[Install]
WantedBy=multi-user.target
`
	dockerUnit := `[Unit]
Description=Docker Application Container Engine
Documentation=https://docs.docker.com
After=network-online.target containerd.service
Wants=network-online.target
Requires=containerd.service

[Service]
Type=notify
ExecStart=/usr/local/bin/dockerd --containerd=/run/containerd/containerd.sock
ExecReload=/bin/kill -s HUP $MAINPID
TimeoutStartSec=0
RestartSec=2
Restart=always
StartLimitBurst=3
StartLimitInterval=60s
LimitNOFILE=infinity
LimitNPROC=infinity
LimitCORE=infinity
TasksMax=infinity
Delegate=yes
KillMode=process
OOMScoreAdjust=-500

[Install]
WantedBy=multi-user.target
`
	if err := os.WriteFile(filepath.Join(dir, "containerd.service"), []byte(containerdUnit), 0o644); err != nil {
		return false, "写入 containerd.service 失败"
	}
	if err := os.WriteFile(filepath.Join(dir, "docker.service"), []byte(dockerUnit), 0o644); err != nil {
		return false, "写入 docker.service 失败"
	}
	return true, ""
}

// ---- Windows Docker Desktop install ----

func (s *Service) installDockerWindows(ctx context.Context) map[string]any {
	steps := make([]installStep, 0, 8)
	fail := func(msg string) map[string]any {
		return map[string]any{"ok": false, "runtime": "docker", "error": msg, "steps": steps}
	}
	installed := false
	if p, ok := s.findTool("winget"); ok {
		if okStep, _ := s.runInstallStep(ctx, &steps, p, "install", "通过 winget 安装 Docker Desktop", 300*time.Second, []string{
			"install", "--id", "Docker.DockerDesktop", "-e", "--silent",
			"--accept-package-agreements", "--accept-source-agreements", "--disable-interactivity",
		}, nil); okStep {
			installed = true
		}
	}
	if !installed {
		if p, ok := s.findTool("choco"); ok {
			if okStep, _ := s.runInstallStep(ctx, &steps, p, "install", "通过 Chocolatey 安装 Docker Desktop", 300*time.Second, []string{
				"install", "docker-desktop", "-y", "--no-progress",
			}, nil); okStep {
				installed = true
			}
		}
	}
	if !installed {
		arch := "amd64"
		if runtime.GOARCH == "arm64" {
			arch = "arm64"
		}
		url := "https://desktop.docker.com/win/main/" + arch + "/Docker%20Desktop%20Installer.exe"
		tmpDir, err := os.MkdirTemp("", "nexpanel-docker-desktop-")
		if err != nil {
			return fail("无法创建临时目录")
		}
		defer os.RemoveAll(tmpDir)
		installer := filepath.Join(tmpDir, "DockerDesktopInstaller.exe")
		if _, msg := s.httpGetFile(ctx, url, installer, 300*time.Second); msg != "" {
			steps = append(steps, installStep{Name: "下载 Docker Desktop 安装器", OK: false, Detail: msg})
			return fail("下载 Docker Desktop 安装器失败：" + msg)
		}
		steps = append(steps, installStep{Name: "下载 Docker Desktop 安装器", OK: true})
		if okStep, _ := s.runInstallStep(ctx, &steps, installer, "install", "运行 Docker Desktop 安装器", 300*time.Second, []string{
			"install", "--quiet", "--accept-license", "--backend=wsl-2",
		}, nil); !okStep {
			return fail("Docker Desktop 安装器执行失败")
		}
		installed = true
	}
	if !installed {
		return fail("Docker Desktop 安装失败：winget、Chocolatey 与直接下载安装均未成功")
	}
	rt, found := s.detectRuntimeNamed("docker")
	if !found {
		// Installer may place docker.exe in a directory that only becomes
		// visible after a reboot; search known locations again.
		return fail("Docker Desktop 安装命令已完成，但未检测到 docker.exe；可能需要重启 Windows 后重试")
	}
	if _, e := s.ensureDefaultDockerMirrors(); e != nil {
		steps = append(steps, installStep{Name: "写入默认 Docker 镜像加速源", OK: false, Detail: e.Message})
	} else {
		steps = append(steps, installStep{Name: "配置默认 Docker 镜像加速源", Detail: s.dockerDaemonPath(), OK: true})
	}
	started, svcMsg := s.startDockerService(ctx, &steps)
	result := map[string]any{
		"ok": true, "runtime": "docker", "path": rt.path,
		"installed": true, "already_installed": false,
		"service_started": started, "steps": steps,
		"version":      s.dockerVersion(ctx, rt.path),
		"mirrors_path": s.dockerDaemonPath(),
		"message":      "Docker Desktop 安装完成",
	}
	if !started {
		result["warning"] = svcMsg
	}
	return result
}

func stringListArg(args map[string]any, key string) ([]string, *errs.Error) {
	if args[key] == nil {
		return nil, nil
	}
	switch v := args[key].(type) {
	case []string:
		return append([]string(nil), v...), nil
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, errs.Invalid("%s 必须是字符串数组", key)
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, errs.Invalid("%s 必须是字符串数组", key)
	}
}

const containersMirrorsRelPath = "etc/containers/registries.conf.d/999-nexpanel-mirrors.conf"

var validMirrorPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:\[\]/-]{1,252}$`)

func normalizeContainersMirror(raw string) (string, bool) {
	m := strings.TrimSpace(raw)
	m = strings.TrimPrefix(m, "https://")
	m = strings.TrimPrefix(m, "http://")
	m = strings.TrimRight(m, "/")
	if !validMirrorPattern.MatchString(m) {
		return "", false
	}
	return m, true
}

func normalizeMirrorList(raw []string) ([]string, *errs.Error) {
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		m, ok := normalizeContainersMirror(item)
		if !ok {
			return nil, errs.Invalid("镜像源地址无效：%s", item)
		}
		out = append(out, m)
	}
	return out, nil
}

func renderContainersMirrors(mirrors, ghcrMirrors []string) string {
	var b strings.Builder
	b.WriteString("# Managed by NexPanel containers.app-store\n# Edit in NexPanel > 应用一键部署 > 镜像加速源\n[[registry]]\nlocation = \"docker.io\"\n")
	for _, m := range mirrors {
		b.WriteString("\n[[registry.mirror]]\nlocation = \"")
		b.WriteString(m)
		b.WriteString("\"\n")
	}
	b.WriteString("\n[[registry]]\nlocation = \"ghcr.io\"\n")
	for _, m := range ghcrMirrors {
		b.WriteString("\n[[registry.mirror]]\nlocation = \"")
		b.WriteString(m)
		b.WriteString("\"\n")
	}
	return b.String()
}

// writeContainersMirrors writes the shared containers/podman registry mirror
// configuration. Doing this in the core provider keeps plugins independent of
// filesystem root grants while still supporting both Docker and Podman hosts.
func (s *Service) writeContainersMirrors(mirrors, ghcrMirrors []string) (string, bool, *errs.Error) {
	path := s.hostPath("/" + containersMirrorsRelPath)
	if runtime.GOOS == "windows" {
		return "/" + containersMirrorsRelPath, false, nil
	}
	content := renderContainersMirrors(mirrors, ghcrMirrors)
	if existing, err := os.ReadFile(path); err == nil && string(existing) == content {
		return "/" + containersMirrorsRelPath, false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", false, errs.New(errs.OSOperationFailed, "无法创建容器镜像源配置目录")
	}
	tmp := path + ".nexpanel.tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return "", false, errs.New(errs.OSOperationFailed, "无法写入容器镜像源配置文件")
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", false, errs.New(errs.OSOperationFailed, "无法保存容器镜像源配置文件")
	}
	return "/" + containersMirrorsRelPath, true, nil
}

func (s *Service) opRuntimeMirrors(ctx context.Context, args map[string]any) (any, *errs.Error) {
	if err := allowArgs("runtime_mirrors", args, "mirrors", "ghcr_mirrors"); err != nil {
		return nil, err
	}
	mirrors, e := stringListArg(args, "mirrors")
	if e != nil {
		return nil, e
	}
	ghcrMirrors, e := stringListArg(args, "ghcr_mirrors")
	if e != nil {
		return nil, e
	}
	if len(mirrors) == 0 {
		return nil, errs.Invalid("mirrors 至少需要一个镜像源")
	}
	mirrors, e = normalizeMirrorList(mirrors)
	if e != nil {
		return nil, e
	}
	ghcrMirrors, e = normalizeMirrorList(ghcrMirrors)
	if e != nil {
		return nil, e
	}
	containersPath, containersChanged, e := s.writeContainersMirrors(mirrors, ghcrMirrors)
	if e != nil {
		return nil, e
	}
	rt, ok := s.detectRuntimeNamed("docker")
	if !ok {
		return map[string]any{
			"ok": true, "docker_configured": false, "path": dockerDaemonConfigPath(),
			"containers_configured": true, "containers_path": containersPath, "containers_changed": containersChanged,
			"changed": false, "restarted": false,
			"message": "未检测到 Docker，已写入容器镜像源配置",
		}, nil
	}
	path := s.dockerDaemonPath()
	dockerMirrors := dockerMirrorList(mirrors)
	if len(dockerMirrors) == 0 {
		return nil, errs.Invalid("mirrors 至少需要一个镜像源")
	}
	cfg := map[string]any{}
	var changed bool
	if data, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(data))) > 0 {
		if err := json.Unmarshal(data, &cfg); err != nil {
			return map[string]any{"ok": false, "docker_configured": false, "path": path, "error": "现有 Docker daemon.json 不是合法 JSON，未修改"}, nil
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, errs.New(errs.OSOperationFailed, "无法读取现有 Docker 配置")
	}
	old, _ := json.Marshal(cfg["registry-mirrors"])
	newVal, _ := json.Marshal(dockerMirrors)
	changed = string(old) != string(newVal)
	cfg["registry-mirrors"] = dockerMirrors
	if changed {
		if e := writeJSONFile(path, cfg); e != nil {
			return nil, e
		}
	}
	restarted := false
	warning := ""
	if changed {
		if runtime.GOOS == "windows" {
			warning = "镜像源已写入 " + path + "，请在 Docker Desktop 中重启 Docker 引擎使配置生效"
		} else if tool, toolPath, ok := s.serviceTool(); ok {
			var argv []string
			switch tool {
			case "systemctl":
				argv = []string{"restart", "docker"}
			case "service":
				argv = []string{"docker", "restart"}
			case "rc-service":
				argv = []string{"docker", "restart"}
			case "sv":
				argv = []string{"restart", "docker"}
			}
			if len(argv) > 0 {
				okStep, msg := s.runInstallStep(ctx, &[]installStep{}, toolPath, "service", "重启 Docker 服务", serviceRestartTimeout, argv, nil)
				if !okStep && tool == "systemctl" {
					// Clear systemd's restart rate limit (start-limit-hit) before retrying.
					_, _ = s.runInstallStep(ctx, &[]installStep{}, toolPath, "service", "清理 Docker 服务失败计数", serviceRestartTimeout, []string{"reset-failed", "docker"}, nil)
					okStep, msg = s.runInstallStep(ctx, &[]installStep{}, toolPath, "service", "重新启动 Docker 服务", serviceRestartTimeout, []string{"start", "docker"}, nil)
				}
				if okStep {
					restarted = true
				} else {
					warning = "镜像源已写入 " + path + "，但重启 Docker 服务失败：" + msg
				}
			}
		}
		if warning == "" && !restarted {
			warning = "镜像源已写入 " + path + "，请手动重启 Docker 服务"
		}
	}
	result := map[string]any{
		"ok": true, "docker_configured": true, "path": path,
		"containers_configured": true, "containers_path": containersPath, "containers_changed": containersChanged,
		"changed": changed, "restarted": restarted,
		"version": s.dockerVersion(ctx, rt.path),
	}
	if warning != "" {
		result["warning"] = warning
	}
	return result, nil
}
