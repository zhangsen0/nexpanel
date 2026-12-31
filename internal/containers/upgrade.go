package containers

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

type inspectPortBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}

type inspectContainer struct {
	ID     string `json:"Id"`
	Image  string `json:"Image"`
	Name   string `json:"Name"`
	Config struct {
		Image      string            `json:"Image"`
		Hostname   string            `json:"Hostname"`
		Env        []string          `json:"Env"`
		Cmd        []string          `json:"Cmd"`
		Entrypoint []string          `json:"Entrypoint"`
		Labels     map[string]string `json:"Labels"`
		User       string            `json:"User"`
		WorkingDir string            `json:"WorkingDir"`
	} `json:"Config"`
	State struct {
		Running bool `json:"Running"`
	} `json:"State"`
	HostConfig struct {
		Binds         []string                        `json:"Binds"`
		PortBindings  map[string][]inspectPortBinding `json:"PortBindings"`
		RestartPolicy struct {
			Name              string `json:"Name"`
			MaximumRetryCount int    `json:"MaximumRetryCount"`
		} `json:"RestartPolicy"`
		NetworkMode string `json:"NetworkMode"`
		Privileged  bool   `json:"Privileged"`
		Memory      int64  `json:"Memory"`
		NanoCPUs    int64  `json:"NanoCpus"`
	} `json:"HostConfig"`
}

func specFromInspect(c inspectContainer, image string) (containerSpec, bool) {
	spec := containerSpec{
		image:      image,
		name:       strings.TrimPrefix(c.Name, "/"),
		privileged: c.HostConfig.Privileged,
		user:       strings.TrimSpace(c.Config.User),
		workDir:    strings.TrimSpace(c.Config.WorkingDir),
	}
	if len(c.Config.Cmd) > 0 {
		spec.command = append([]string(nil), c.Config.Cmd...)
	}
	if len(c.Config.Env) > 0 {
		env := map[string]string{}
		for _, item := range c.Config.Env {
			k, v, ok := strings.Cut(item, "=")
			if !ok || k == "" {
				continue
			}
			// Docker/OCI runtime default PATH is safe to preserve only when set by the image;
			// passing all env entries matches docker inspect semantics.
			env[k] = v
		}
		if len(env) > 0 {
			spec.env = env
		}
	}
	if len(c.Config.Labels) > 0 {
		labels := map[string]string{}
		for k, v := range c.Config.Labels {
			labels[k] = v
		}
		spec.labels = labels
	}
	// PortBindings keys look like "3000/tcp".
	for key, bindings := range c.HostConfig.PortBindings {
		proto := "tcp"
		portPart := key
		if p, pr, ok := strings.Cut(key, "/"); ok {
			portPart, proto = p, pr
		}
		containerPort, err := strconv.Atoi(portPart)
		if err != nil || containerPort <= 0 || containerPort > 65535 {
			continue
		}
		if proto != "tcp" && proto != "udp" {
			continue
		}
		if len(bindings) == 0 {
			continue
		}
		for _, b := range bindings {
			hostPort, err := strconv.Atoi(strings.TrimSpace(b.HostPort))
			if err != nil || hostPort <= 0 || hostPort > 65535 {
				continue
			}
			spec.ports = append(spec.ports, portSpec{host: hostPort, container: containerPort, protocol: proto})
		}
	}
	for _, bind := range c.HostConfig.Binds {
		parts := strings.Split(bind, ":")
		if len(parts) < 2 {
			continue
		}
		source, target := parts[0], parts[1]
		if source == "" || target == "" {
			continue
		}
		readOnly := false
		if len(parts) >= 3 && strings.Contains(parts[2], "ro") {
			readOnly = true
		}
		spec.volumes = append(spec.volumes, volumeSpec{source: source, target: target, readOnly: readOnly})
	}
	network := strings.TrimSpace(c.HostConfig.NetworkMode)
	if network != "" && network != "default" {
		spec.network = network
	}
	switch c.HostConfig.RestartPolicy.Name {
	case "always", "unless-stopped":
		spec.restart = c.HostConfig.RestartPolicy.Name
	case "on-failure":
		if c.HostConfig.RestartPolicy.MaximumRetryCount > 0 {
			spec.restart = fmt.Sprintf("on-failure:%d", c.HostConfig.RestartPolicy.MaximumRetryCount)
		} else {
			spec.restart = "on-failure"
		}
	}
	if c.HostConfig.Memory > 0 {
		spec.memoryMB = int(c.HostConfig.Memory / (1024 * 1024))
	}
	if c.HostConfig.NanoCPUs > 0 {
		spec.cpus = float64(c.HostConfig.NanoCPUs) / 1e9
	}
	hostname := strings.TrimSpace(c.Config.Hostname)
	if hostname != "" && !(len(c.ID) >= 12 && hostname == c.ID[:12]) && hostname != strings.TrimPrefix(c.Name, "/") {
		spec.hostname = hostname
	}
	return spec, c.State.Running
}

func (s *Service) opImageUpgrade(ctx context.Context, args map[string]any) (any, *errs.Error) {
	if err := allowArgs("image_upgrade", args, "id", "image"); err != nil {
		return nil, err
	}
	id, err := requiredString(args, "id")
	if err != nil {
		return nil, err
	}
	if !validContainerRef(id) {
		return nil, errs.Invalid("invalid \"id\": must be a valid container id or name")
	}
	overrideImage, _, err := optionalString(args, "image")
	if err != nil {
		return nil, err
	}
	if overrideImage != "" && !validImageRef(overrideImage) {
		return nil, errs.Invalid("invalid \"image\": must be a valid image reference")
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
	var objects []inspectContainer
	if err := json.Unmarshal(res.stdout, &objects); err != nil || len(objects) != 1 {
		return nil, invalidRuntimeOutput(rt, "inspect")
	}
	c := objects[0]
	originalImage := overrideImage
	if originalImage == "" {
		originalImage = c.Config.Image
	}
	if originalImage == "" || !validImageRef(originalImage) {
		return nil, errs.New(errs.OSOperationFailed, "container runtime inspect failed: invalid container image reference")
	}
	cfg := s.loadPullProxyConfig()
	targetImage := originalImage
	if rewritten, ok := rewritePullImage(cfg.Prefix, originalImage); ok {
		targetImage = rewritten
	}
	// Pull first so a failed pull never stops the running container.
	pullImage := targetImage
	if _, perr := s.execute(ctx, rt, "image_pull", 0, []string{"pull", pullImage}, false); perr != nil && cfg.AllowDirectFallback && pullImage != originalImage && ctx.Err() == nil {
		if _, retryErr := s.execute(ctx, rt, "image_pull", 0, []string{"pull", originalImage}, false); retryErr == nil {
			targetImage = originalImage
		} else {
			return nil, retryErr
		}
	} else if perr != nil {
		return nil, perr
	}
	// Compare the pulled image ID with the image currently used by the container.
	newImageIDRes, ierr := s.execute(ctx, rt, "image_inspect", 0, []string{"image", "inspect", "--format", "{{.Id}}", targetImage}, false)
	if ierr != nil {
		return nil, ierr
	}
	newImageID := strings.TrimSpace(string(newImageIDRes.stdout))
	if newImageID != "" && c.Image != "" && newImageID == c.Image {
		return map[string]any{
			"success": true, "action": "image_upgrade", "runtime": rt.name,
			"name": strings.TrimPrefix(c.Name, "/"), "image": targetImage,
			"image_id": newImageID, "updated": false, "message": "镜像已是最新，无需重建容器",
		}, nil
	}
	newSpec, wasRunning := specFromInspect(c, targetImage)
	if newSpec.name == "" {
		return nil, errs.New(errs.OSOperationFailed, "container runtime inspect failed: missing container name")
	}
	oldSpec, _ := specFromInspect(c, c.Image)
	tmpDir, tmpErr := os.MkdirTemp("", "nexpanel-container-upgrade-*")
	if tmpErr != nil {
		return nil, errs.New(errs.OSOperationFailed, "无法创建临时容器 ID 文件")
	}
	defer os.RemoveAll(tmpDir)
	// Remove the old container only after the new image is present locally.
	if _, rerr := s.execute(ctx, rt, "remove", 0, []string{"rm", "--force", newSpec.name}, false); rerr != nil {
		return nil, rerr
	}
	op := "run"
	if !wasRunning {
		op = "create"
	}
	cidPath := filepath.Join(tmpDir, "cid")
	_, runErr := s.execute(ctx, rt, op, 0, buildContainerArgv(op, newSpec, cidPath), false)
	if runErr != nil && ctx.Err() == nil {
		// Roll back by recreating with the old image ID (still present locally).
		_ = os.Remove(cidPath)
		if oldSpec.image != "" {
			if rbErr := s.runWithImage(ctx, rt, op, oldSpec, cidPath); rbErr != nil {
				return nil, errs.New(errs.OSOperationFailed, "重建容器失败，且回滚旧容器也失败；数据卷仍保留")
			}
			return nil, errs.New(errs.OSOperationFailed, "重建容器失败，已回滚到升级前镜像")
		}
	}
	if runErr != nil {
		return nil, runErr
	}
	cidBytes, readErr := readBoundedFile(cidPath, maxCIDFileBytes)
	if readErr != nil {
		return nil, errs.New(errs.OSOperationFailed, "container runtime upgrade failed: runtime did not provide a container id")
	}
	newID := strings.TrimSpace(string(cidBytes))
	if !validContainerRef(newID) {
		return nil, errs.New(errs.OSOperationFailed, "container runtime upgrade failed: runtime returned an invalid container id")
	}
	return map[string]any{
		"success": true, "action": "image_upgrade", "runtime": rt.name,
		"id": newID, "name": newSpec.name, "image": targetImage,
		"old_image": originalImage, "old_image_id": c.Image, "image_id": newImageID,
		"updated": true, "started": wasRunning,
	}, nil
}

func (s *Service) runWithImage(ctx context.Context, rt runtimeInfo, op string, spec containerSpec, cidPath string) *errs.Error {
	_, err := s.execute(ctx, rt, op, 0, buildContainerArgv(op, spec, cidPath), false)
	return err
}
