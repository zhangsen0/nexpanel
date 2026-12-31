package containers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

const (
	defaultLogTail   = 200
	maxCIDFileBytes  = 256
	jsonListTemplate = "{{json .}}"
)

func invalidRuntimeOutput(rt runtimeInfo, operation string) *errs.Error {
	return &errs.Error{
		Code:     errs.OSOperationFailed,
		Message:  "container runtime " + operation + " failed: runtime returned invalid JSON output",
		Platform: rt.name,
	}
}

func outputTooLarge(rt runtimeInfo, operation string) *errs.Error {
	return &errs.Error{
		Code:     errs.OSOperationFailed,
		Message:  "container runtime " + operation + " failed: runtime output exceeded the configured limit",
		Platform: rt.name,
	}
}

func parseJSONLines(data []byte) ([]map[string]any, bool) {
	items := make([]map[string]any, 0)
	for _, line := range bytes.Split(data, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var item map[string]any
		if err := json.Unmarshal(line, &item); err != nil || item == nil {
			return nil, false
		}
		items = append(items, item)
	}
	return items, true
}

func (s *Service) opStatus(ctx context.Context, args map[string]any) (any, *errs.Error) {
	if err := allowArgs("status", args); err != nil {
		return nil, err
	}
	rt, err := s.requireRuntime()
	if err != nil {
		return nil, err
	}
	res, err := s.execute(ctx, rt, "status", 0, []string{"--version"}, false)
	if err != nil {
		return nil, err
	}
	if res.stdoutTruncated {
		return nil, outputTooLarge(rt, "status")
	}
	match := versionPattern.FindSubmatch(res.stdout)
	if len(match) != 2 || len(match[1]) == 0 {
		return nil, &errs.Error{
			Code:     errs.OSOperationFailed,
			Message:  "container runtime status failed: version could not be determined",
			Platform: rt.name,
		}
	}
	return map[string]any{
		"runtime": rt.name,
		"path":    rt.path,
		"version": string(match[1]),
	}, nil
}

func (s *Service) opList(ctx context.Context, args map[string]any) (any, *errs.Error) {
	if err := allowArgs("list", args, "all", "limit"); err != nil {
		return nil, err
	}
	all, allSet, err := optionalBool(args, "all")
	if err != nil {
		return nil, err
	}
	if !allSet {
		// The default is to include stopped containers, matching the
		// documented `ps -a` command. Pass all=false to show only running ones.
		all = true
	}
	limit, limitSet, err := optionalInt(args, "limit")
	if err != nil {
		return nil, err
	}
	if limitSet && (limit < 0 || limit > maxListLimit) {
		return nil, errs.Invalid("argument \"limit\" must be between 0 and %d", maxListLimit)
	}
	rt, err := s.requireRuntime()
	if err != nil {
		return nil, err
	}
	argv := []string{"ps"}
	if all {
		argv = append(argv, "-a")
	}
	argv = append(argv, "--no-trunc", "--format", jsonListTemplate)
	res, err := s.execute(ctx, rt, "list", 0, argv, false)
	if err != nil {
		return nil, err
	}
	if res.stdoutTruncated {
		return nil, outputTooLarge(rt, "list")
	}
	containers, ok := parseJSONLines(res.stdout)
	if !ok {
		return nil, invalidRuntimeOutput(rt, "list")
	}
	if limit > 0 && len(containers) > limit {
		containers = containers[:limit]
	}
	return map[string]any{
		"runtime":    rt.name,
		"containers": containers,
		"count":      len(containers),
	}, nil
}

func (s *Service) opInspect(ctx context.Context, args map[string]any) (any, *errs.Error) {
	id, err := validateContainerID("inspect", args)
	if err != nil {
		return nil, err
	}
	rt, err := s.requireRuntime()
	if err != nil {
		return nil, err
	}
	res, err := s.execute(ctx, rt, "inspect", 0, []string{"inspect", id}, false)
	if err != nil {
		return nil, err
	}
	if res.stdoutTruncated {
		return nil, outputTooLarge(rt, "inspect")
	}
	var objects []any
	if err := json.Unmarshal(res.stdout, &objects); err != nil || objects == nil {
		return nil, invalidRuntimeOutput(rt, "inspect")
	}
	return map[string]any{
		"runtime": rt.name,
		"objects": objects,
		"count":   len(objects),
	}, nil
}

func (s *Service) opLogs(ctx context.Context, args map[string]any) (any, *errs.Error) {
	if err := allowArgs("logs", args, "id", "tail", "timestamps"); err != nil {
		return nil, err
	}
	id, err := requiredString(args, "id")
	if err != nil {
		return nil, err
	}
	if !validContainerRef(id) {
		return nil, errs.Invalid("invalid \"id\": must be a valid container id or name")
	}
	tail := defaultLogTail
	if v, present, e := optionalInt(args, "tail"); e != nil {
		return nil, e
	} else if present {
		if v < 1 || v > maxTailLines {
			return nil, errs.Invalid("argument \"tail\" must be between 1 and %d", maxTailLines)
		}
		tail = v
	}
	timestamps, _, err := optionalBool(args, "timestamps")
	if err != nil {
		return nil, err
	}
	rt, err := s.requireRuntime()
	if err != nil {
		return nil, err
	}
	argv := []string{"logs", "--tail", strconv.Itoa(tail)}
	if timestamps {
		argv = append(argv, "--timestamps")
	}
	argv = append(argv, id)
	res, err := s.execute(ctx, rt, "logs", 0, argv, true)
	if err != nil {
		return nil, err
	}
	logs := strings.ToValidUTF8(string(res.stdout), "\uFFFD")
	return map[string]any{
		"runtime":   rt.name,
		"id":        id,
		"logs":      logs,
		"truncated": res.stdoutTruncated,
	}, nil
}

func (s *Service) listResource(ctx context.Context, operation, key string, args map[string]any, argv []string) (any, *errs.Error) {
	if err := allowArgs(operation, args); err != nil {
		return nil, err
	}
	rt, err := s.requireRuntime()
	if err != nil {
		return nil, err
	}
	res, err := s.execute(ctx, rt, operation, 0, argv, false)
	if err != nil {
		return nil, err
	}
	if res.stdoutTruncated {
		return nil, outputTooLarge(rt, operation)
	}
	items, ok := parseJSONLines(res.stdout)
	if !ok {
		return nil, invalidRuntimeOutput(rt, operation)
	}
	return map[string]any{
		"runtime": rt.name,
		key:       items,
		"count":   len(items),
	}, nil
}

func (s *Service) opImages(ctx context.Context, args map[string]any) (any, *errs.Error) {
	return s.listResource(ctx, "images", "images", args, []string{"images", "--no-trunc", "--format", jsonListTemplate})
}

func (s *Service) opVolumes(ctx context.Context, args map[string]any) (any, *errs.Error) {
	return s.listResource(ctx, "volumes", "volumes", args, []string{"volume", "ls", "--format", jsonListTemplate})
}

func (s *Service) opNetworks(ctx context.Context, args map[string]any) (any, *errs.Error) {
	return s.listResource(ctx, "networks", "networks", args, []string{"network", "ls", "--format", jsonListTemplate})
}

func controlSuccess(rt runtimeInfo, action, id string) map[string]any {
	return map[string]any{
		"runtime": rt.name,
		"id":      id,
		"action":  action,
		"success": true,
	}
}

func resourceSuccess(rt runtimeInfo, action, name string) map[string]any {
	return map[string]any{
		"runtime": rt.name,
		"name":    name,
		"action":  action,
		"success": true,
	}
}

func (s *Service) opStart(ctx context.Context, args map[string]any) (any, *errs.Error) {
	id, err := validateContainerID("start", args)
	if err != nil {
		return nil, err
	}
	rt, err := s.requireRuntime()
	if err != nil {
		return nil, err
	}
	if _, err := s.execute(ctx, rt, "start", 0, []string{"start", id}, false); err != nil {
		return nil, err
	}
	return controlSuccess(rt, "start", id), nil
}

// timeoutArg validates the optional seconds value shared by stop/restart/kill.
func timeoutArg(operation string, args map[string]any) (int, bool, *errs.Error) {
	timeout, present, err := optionalInt(args, "timeout")
	if err != nil {
		return 0, false, err
	}
	if present && (timeout < 0 || timeout > maxTimeoutSeconds) {
		return 0, false, errs.Invalid("argument \"timeout\" must be between 0 and %d", maxTimeoutSeconds)
	}
	return timeout, present, nil
}

func (s *Service) opStop(ctx context.Context, args map[string]any) (any, *errs.Error) {
	if err := allowArgs("stop", args, "id", "timeout"); err != nil {
		return nil, err
	}
	id, err := requiredString(args, "id")
	if err != nil {
		return nil, err
	}
	if !validContainerRef(id) {
		return nil, errs.Invalid("invalid \"id\": must be a valid container id or name")
	}
	timeout, present, err := timeoutArg("stop", args)
	if err != nil {
		return nil, err
	}
	rt, err := s.requireRuntime()
	if err != nil {
		return nil, err
	}
	argv := []string{"stop"}
	if present {
		argv = append(argv, "--time", strconv.Itoa(timeout))
	}
	argv = append(argv, id)
	if _, err := s.execute(ctx, rt, "stop", 0, argv, false); err != nil {
		return nil, err
	}
	return controlSuccess(rt, "stop", id), nil
}

func (s *Service) opRestart(ctx context.Context, args map[string]any) (any, *errs.Error) {
	if err := allowArgs("restart", args, "id", "timeout"); err != nil {
		return nil, err
	}
	id, err := requiredString(args, "id")
	if err != nil {
		return nil, err
	}
	if !validContainerRef(id) {
		return nil, errs.Invalid("invalid \"id\": must be a valid container id or name")
	}
	timeout, present, err := timeoutArg("restart", args)
	if err != nil {
		return nil, err
	}
	rt, err := s.requireRuntime()
	if err != nil {
		return nil, err
	}
	argv := []string{"restart"}
	if present {
		argv = append(argv, "--time", strconv.Itoa(timeout))
	}
	argv = append(argv, id)
	if _, err := s.execute(ctx, rt, "restart", 0, argv, false); err != nil {
		return nil, err
	}
	return controlSuccess(rt, "restart", id), nil
}

func (s *Service) opKill(ctx context.Context, args map[string]any) (any, *errs.Error) {
	if err := allowArgs("kill", args, "id", "timeout"); err != nil {
		return nil, err
	}
	id, err := requiredString(args, "id")
	if err != nil {
		return nil, err
	}
	if !validContainerRef(id) {
		return nil, errs.Invalid("invalid \"id\": must be a valid container id or name")
	}
	timeout, present, err := timeoutArg("kill", args)
	if err != nil {
		return nil, err
	}
	rt, err := s.requireRuntime()
	if err != nil {
		return nil, err
	}
	// Neither docker kill nor podman kill accepts a grace-period flag: kill
	// sends its signal immediately. The optional timeout is therefore applied
	// as this client invocation's deadline. A zero value uses the service
	// command timeout.
	var commandTimeout time.Duration
	if present && timeout > 0 {
		commandTimeout = time.Duration(timeout) * time.Second
	}
	if _, err := s.execute(ctx, rt, "kill", commandTimeout, []string{"kill", id}, false); err != nil {
		return nil, err
	}
	return controlSuccess(rt, "kill", id), nil
}

func (s *Service) opRemove(ctx context.Context, args map[string]any) (any, *errs.Error) {
	if err := allowArgs("remove", args, "id", "force", "volumes"); err != nil {
		return nil, err
	}
	id, err := requiredString(args, "id")
	if err != nil {
		return nil, err
	}
	if !validContainerRef(id) {
		return nil, errs.Invalid("invalid \"id\": must be a valid container id or name")
	}
	force, _, err := optionalBool(args, "force")
	if err != nil {
		return nil, err
	}
	volumes, _, err := optionalBool(args, "volumes")
	if err != nil {
		return nil, err
	}
	rt, err := s.requireRuntime()
	if err != nil {
		return nil, err
	}
	argv := []string{"rm"}
	if force {
		argv = append(argv, "--force")
	}
	if volumes {
		argv = append(argv, "--volumes")
	}
	argv = append(argv, id)
	if _, err := s.execute(ctx, rt, "remove", 0, argv, false); err != nil {
		return nil, err
	}
	return controlSuccess(rt, "remove", id), nil
}

func (s *Service) opImagePull(ctx context.Context, args map[string]any) (any, *errs.Error) {
	if err := allowArgs("image_pull", args, "name"); err != nil {
		return nil, err
	}
	name, err := requiredString(args, "name")
	if err != nil {
		return nil, err
	}
	if !validImageRef(name) {
		return nil, errs.Invalid("invalid \"name\": must be a valid image reference")
	}
	rt, err := s.requireRuntime()
	if err != nil {
		return nil, err
	}
	originalImage := name
	cfg := s.loadPullProxyConfig()
	if target, ok := rewritePullImage(cfg.Prefix, name); ok {
		name = target
	}
	if _, err := s.execute(ctx, rt, "image_pull", 0, []string{"pull", name}, false); err != nil {
		if name != originalImage && cfg.AllowDirectFallback && ctx.Err() == nil {
			if _, retryErr := s.execute(ctx, rt, "image_pull", 0, []string{"pull", originalImage}, false); retryErr == nil {
				result := resourceSuccess(rt, "image_pull", originalImage)
				result["fallback"] = "direct"
				return result, nil
			} else {
				return nil, retryErr
			}
		}
		return nil, err
	}
	result := resourceSuccess(rt, "image_pull", originalImage)
	if name != originalImage {
		result["pulled_image"] = name
	}
	return result, nil
}

func (s *Service) opImageRemove(ctx context.Context, args map[string]any) (any, *errs.Error) {
	if err := allowArgs("image_remove", args, "name", "force"); err != nil {
		return nil, err
	}
	name, err := requiredString(args, "name")
	if err != nil {
		return nil, err
	}
	if !validImageRef(name) {
		return nil, errs.Invalid("invalid \"name\": must be a valid image reference")
	}
	force, _, err := optionalBool(args, "force")
	if err != nil {
		return nil, err
	}
	rt, err := s.requireRuntime()
	if err != nil {
		return nil, err
	}
	argv := []string{"rmi"}
	if force {
		argv = append(argv, "--force")
	}
	argv = append(argv, name)
	if _, err := s.execute(ctx, rt, "image_remove", 0, argv, false); err != nil {
		return nil, err
	}
	return resourceSuccess(rt, "image_remove", name), nil
}

func (s *Service) opVolumeCreate(ctx context.Context, args map[string]any) (any, *errs.Error) {
	name, err := validateResourceName("volume_create", args)
	if err != nil {
		return nil, err
	}
	rt, err := s.requireRuntime()
	if err != nil {
		return nil, err
	}
	if _, err := s.execute(ctx, rt, "volume_create", 0, []string{"volume", "create", name}, false); err != nil {
		// Retrying a deployment may recreate an existing volume. Treat an
		// existing volume (verified via inspect) as a successful no-op so
		// steps after a partial failure can be resumed safely.
		if _, inspectErr := s.execute(ctx, rt, "volume_create", 0, []string{"volume", "inspect", name}, false); inspectErr == nil {
			out := resourceSuccess(rt, "volume_create", name)
			out["existed"] = true
			return out, nil
		}
		return nil, err
	}
	return resourceSuccess(rt, "volume_create", name), nil
}

func (s *Service) opVolumeRemove(ctx context.Context, args map[string]any) (any, *errs.Error) {
	name, err := validateResourceName("volume_remove", args)
	if err != nil {
		return nil, err
	}
	rt, err := s.requireRuntime()
	if err != nil {
		return nil, err
	}
	if _, err := s.execute(ctx, rt, "volume_remove", 0, []string{"volume", "rm", name}, false); err != nil {
		return nil, err
	}
	return resourceSuccess(rt, "volume_remove", name), nil
}

func (s *Service) opNetworkCreate(ctx context.Context, args map[string]any) (any, *errs.Error) {
	name, err := validateResourceName("network_create", args)
	if err != nil {
		return nil, err
	}
	rt, err := s.requireRuntime()
	if err != nil {
		return nil, err
	}
	if _, err := s.execute(ctx, rt, "network_create", 0, []string{"network", "create", name}, false); err != nil {
		// Idempotent create: if the network already exists, allow deploy
		// retries to continue instead of failing with CONFLICT.
		if _, inspectErr := s.execute(ctx, rt, "network_create", 0, []string{"network", "inspect", name}, false); inspectErr == nil {
			out := resourceSuccess(rt, "network_create", name)
			out["existed"] = true
			return out, nil
		}
		return nil, err
	}
	return resourceSuccess(rt, "network_create", name), nil
}

func (s *Service) opNetworkRemove(ctx context.Context, args map[string]any) (any, *errs.Error) {
	name, err := validateResourceName("network_remove", args)
	if err != nil {
		return nil, err
	}
	rt, err := s.requireRuntime()
	if err != nil {
		return nil, err
	}
	if _, err := s.execute(ctx, rt, "network_remove", 0, []string{"network", "rm", name}, false); err != nil {
		return nil, err
	}
	return resourceSuccess(rt, "network_remove", name), nil
}

// buildContainerArgv builds create/run argv. Every value is passed as its own
// argument. `--` terminates runtime option parsing before the image so the
// container command can safely begin with a dash.
func buildContainerArgv(operation string, spec containerSpec, cidPath string) []string {
	argv := []string{operation}
	if operation == "run" {
		argv = append(argv, "-d")
	}
	if spec.name != "" {
		argv = append(argv, "--name", spec.name)
	}
	argv = append(argv, "--cidfile", cidPath)
	envKeys := make([]string, 0, len(spec.env))
	for key := range spec.env {
		envKeys = append(envKeys, key)
	}
	sort.Strings(envKeys)
	for _, key := range envKeys {
		argv = append(argv, "--env", key+"="+spec.env[key])
	}
	for _, port := range spec.ports {
		argv = append(argv, "--publish", fmt.Sprintf("%d:%d/%s", port.host, port.container, port.protocol))
	}
	for _, volume := range spec.volumes {
		mount := volume.source + ":" + volume.target
		if volume.readOnly {
			mount += ":ro"
		}
		argv = append(argv, "--volume", mount)
	}
	labelKeys := make([]string, 0, len(spec.labels))
	for key := range spec.labels {
		labelKeys = append(labelKeys, key)
	}
	sort.Strings(labelKeys)
	for _, key := range labelKeys {
		argv = append(argv, "--label", key+"="+spec.labels[key])
	}
	if spec.network != "" {
		argv = append(argv, "--network", spec.network)
	}
	if spec.restart != "" {
		argv = append(argv, "--restart", spec.restart)
	}
	if spec.privileged {
		argv = append(argv, "--privileged")
	}
	if spec.memoryMB > 0 {
		argv = append(argv, "--memory", strconv.Itoa(spec.memoryMB)+"m")
	}
	if spec.cpus > 0 {
		argv = append(argv, "--cpus", strconv.FormatFloat(spec.cpus, 'f', -1, 64))
	}
	if spec.hostname != "" {
		argv = append(argv, "--hostname", spec.hostname)
	}
	if spec.user != "" {
		argv = append(argv, "--user", spec.user)
	}
	if spec.workDir != "" {
		argv = append(argv, "--workdir", spec.workDir)
	}
	argv = append(argv, "--", spec.image)
	argv = append(argv, spec.command...)
	return argv
}

func readBoundedFile(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("file too large")
	}
	return data, nil
}

func (s *Service) opCreateOrRun(ctx context.Context, operation string, args map[string]any) (any, *errs.Error) {
	spec, err := parseContainerSpec(operation, args)
	if err != nil {
		return nil, err
	}
	rt, err := s.requireRuntime()
	if err != nil {
		return nil, err
	}
	tmpDir, tmpErr := os.MkdirTemp("", "nexpanel-container-cid-*")
	if tmpErr != nil {
		return nil, &errs.Error{
			Code:     errs.OSOperationFailed,
			Message:  "container runtime " + operation + " failed: could not create a temporary container id file",
			Platform: rt.name,
		}
	}
	defer os.RemoveAll(tmpDir)
	cidPath := filepath.Join(tmpDir, "cid")
	originalImage := spec.image
	cfg := s.loadPullProxyConfig()
	usedPrefix := false
	if target, ok := rewritePullImage(cfg.Prefix, spec.image); ok {
		spec.image = target
		usedPrefix = true
	}
	argv := buildContainerArgv(operation, spec, cidPath)
	if _, err := s.execute(ctx, rt, operation, 0, argv, false); err != nil {
		if usedPrefix && cfg.AllowDirectFallback && ctx.Err() == nil {
			_ = os.Remove(cidPath)
			spec.image = originalImage
			argv = buildContainerArgv(operation, spec, cidPath)
			if _, retryErr := s.execute(ctx, rt, operation, 0, argv, false); retryErr != nil {
				return nil, retryErr
			}
		} else {
			return nil, err
		}
	}
	cidBytes, readErr := readBoundedFile(cidPath, maxCIDFileBytes)
	if readErr != nil {
		return nil, &errs.Error{
			Code:     errs.OSOperationFailed,
			Message:  "container runtime " + operation + " failed: runtime did not provide a container id",
			Platform: rt.name,
		}
	}
	id := strings.TrimSpace(string(cidBytes))
	if !validContainerRef(id) {
		return nil, &errs.Error{
			Code:     errs.OSOperationFailed,
			Message:  "container runtime " + operation + " failed: runtime returned an invalid container id",
			Platform: rt.name,
		}
	}
	result := map[string]any{
		"runtime": rt.name,
		"id":      id,
	}
	if spec.name != "" {
		result["name"] = spec.name
	}
	if usedPrefix {
		result["pulled_image"] = spec.image
	}
	return result, nil
}
