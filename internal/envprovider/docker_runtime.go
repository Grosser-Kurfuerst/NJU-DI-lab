package envprovider

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"njudilab/internal/model"
)

// DockerRuntime 通过 Docker Engine HTTP API（支持 mTLS）完成容器与网关操作。
type DockerRuntime struct {
	mu      sync.Mutex
	clients map[string]*dockerConn
}

// NewDockerRuntime 构造 Docker 运行时。
func NewDockerRuntime() *DockerRuntime {
	return &DockerRuntime{clients: make(map[string]*dockerConn)}
}

type dockerConn struct {
	base       string
	hostHeader string
	httpClient *http.Client
	dial       func(ctx context.Context) (net.Conn, error)
}

func (r *DockerRuntime) client(host *model.LabHost) (*dockerConn, error) {
	key := fmt.Sprintf("%s|%d|%s", host.IP, host.DockerPort, host.TLSCertDir)
	r.mu.Lock()
	defer r.mu.Unlock()
	if client, ok := r.clients[key]; ok {
		return client, nil
	}
	client, err := newDockerConn(host)
	if err != nil {
		return nil, err
	}
	r.clients[key] = client
	return client, nil
}

func newDockerConn(host *model.LabHost) (*dockerConn, error) {
	if strings.HasPrefix(host.IP, "unix://") {
		socket := strings.TrimPrefix(host.IP, "unix://")
		transport := &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
		}
		return &dockerConn{
			base: "http://docker", hostHeader: "docker",
			httpClient: &http.Client{Transport: transport},
			dial: func(ctx context.Context) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
		}, nil
	}

	addr := net.JoinHostPort(host.IP, strconv.Itoa(host.DockerPort))
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	if host.TLSCertDir == "" {
		transport := &http.Transport{DialContext: dialer.DialContext}
		return &dockerConn{
			base: "http://" + addr, hostHeader: addr,
			httpClient: &http.Client{Transport: transport},
			dial: func(ctx context.Context) (net.Conn, error) {
				return dialer.DialContext(ctx, "tcp", addr)
			},
		}, nil
	}
	caPEM, err := os.ReadFile(filepath.Join(host.TLSCertDir, "ca.pem"))
	if err != nil {
		return nil, fmt.Errorf("读取 Docker CA 证书失败: %w", err)
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(host.TLSCertDir, "cert.pem"), filepath.Join(host.TLSCertDir, "key.pem"))
	if err != nil {
		return nil, fmt.Errorf("读取 Docker 客户端证书失败: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("Docker CA 证书无效")
	}
	tlsConfig := &tls.Config{
		RootCAs:      pool,
		Certificates: []tls.Certificate{cert},
		ServerName:   host.IP,
		MinVersion:   tls.VersionTLS12,
	}
	transport := &http.Transport{TLSClientConfig: tlsConfig, DialContext: dialer.DialContext, TLSHandshakeTimeout: 5 * time.Second}
	return &dockerConn{
		base: "https://" + addr, hostHeader: addr,
		httpClient: &http.Client{Transport: transport},
		dial: func(ctx context.Context) (net.Conn, error) {
			raw, err := dialer.DialContext(ctx, "tcp", addr)
			if err != nil {
				return nil, err
			}
			if deadline, ok := ctx.Deadline(); ok {
				_ = raw.SetDeadline(deadline)
			}
			return tls.Client(raw, tlsConfig), nil
		},
	}, nil
}

func (c *dockerConn) doRaw(ctx context.Context, method, path string, body io.Reader, contentType string, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return 0, err
	}
	req.Host = c.hostHeader
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, fmt.Errorf("docker API %s %s: %d %s", method, path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil && err != io.EOF {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

func (c *dockerConn) do(ctx context.Context, method, path string, body, out any) (int, error) {
	var reader io.Reader
	contentType := ""
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		reader = bytes.NewReader(raw)
		contentType = "application/json"
	}
	return c.doRaw(ctx, method, path, reader, contentType, out)
}

type dockerInspect struct {
	ID     string `json:"Id"`
	Name   string `json:"Name"`
	Config struct {
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	State struct {
		Running bool   `json:"Running"`
		Status  string `json:"Status"`
	} `json:"State"`
	NetworkSettings struct {
		Networks map[string]struct {
			IPAddress string `json:"IPAddress"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}

func toContainerInfo(item dockerInspect) ContainerInfo {
	info := ContainerInfo{
		ID: item.ID, Name: strings.TrimPrefix(item.Name, "/"), Status: item.State.Status,
		Running: item.State.Running, Labels: item.Config.Labels,
	}
	if network, ok := item.NetworkSettings.Networks["lab_net"]; ok {
		info.IP = network.IPAddress
	}
	return info
}

type dockerList struct {
	ID              string            `json:"Id"`
	Names           []string          `json:"Names"`
	State           string            `json:"State"`
	Status          string            `json:"Status"`
	Labels          map[string]string `json:"Labels"`
	NetworkSettings struct {
		Networks map[string]struct {
			IPAddress string `json:"IPAddress"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}

func (r *DockerRuntime) Ping(ctx context.Context, host *model.LabHost) error {
	client, err := r.client(host)
	if err != nil {
		return err
	}
	status, err := client.do(ctx, http.MethodGet, "/_ping", nil, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("Docker ping 返回 %d", status)
	}
	return nil
}

func (r *DockerRuntime) Create(ctx context.Context, host *model.LabHost, spec ContainerSpec) (string, error) {
	client, err := r.client(host)
	if err != nil {
		return "", err
	}
	memory := int64(spec.MemoryMB) << 20
	body := map[string]any{
		"Image":  spec.Image,
		"Labels": map[string]string{"lab_managed": "true", "lab_env_id": strconv.FormatInt(spec.EnvID, 10), "lab_group_no": strconv.Itoa(spec.GroupNo)},
		"HostConfig": map[string]any{
			"Binds":         []string{spec.WorkspaceHost + ":/workspace", "/data/public_pkgs:/opt/packages:ro"},
			"ExtraHosts":    []string{"mirrors.nju.edu.cn:210.28.130.3"},
			"NanoCPUs":      int64(spec.CPUCores) * 1_000_000_000,
			"Memory":        memory,
			"MemorySwap":    memory,
			"PidsLimit":     int64(1024),
			"Privileged":    false,
			"NetworkMode":   "lab_net",
			"RestartPolicy": map[string]any{"Name": "no"},
		},
		"NetworkingConfig": map[string]any{
			"EndpointsConfig": map[string]any{
				"lab_net": map[string]any{"IPAMConfig": map[string]any{"IPv4Address": spec.IP}},
			},
		},
	}
	var created struct {
		ID string `json:"Id"`
	}
	path := "/containers/create?name=" + url.QueryEscape(spec.Name)
	if _, err := client.do(ctx, http.MethodPost, path, body, &created); err != nil {
		return "", err
	}
	return created.ID, nil
}

func (r *DockerRuntime) Start(ctx context.Context, host *model.LabHost, containerID string) error {
	client, err := r.client(host)
	if err != nil {
		return err
	}
	_, err = client.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(containerID)+"/start", nil, nil)
	return err
}

func (r *DockerRuntime) Stop(ctx context.Context, host *model.LabHost, containerID string) error {
	client, err := r.client(host)
	if err != nil {
		return err
	}
	_, err = client.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(containerID)+"/stop?t=10", nil, nil)
	return err
}

func (r *DockerRuntime) Remove(ctx context.Context, host *model.LabHost, containerID string) error {
	client, err := r.client(host)
	if err != nil {
		return err
	}
	status, err := client.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(containerID)+"?force=1", nil, nil)
	if status == http.StatusNotFound {
		return nil
	}
	return err
}

func (r *DockerRuntime) Inspect(ctx context.Context, host *model.LabHost, containerID string) (ContainerInfo, bool, error) {
	client, err := r.client(host)
	if err != nil {
		return ContainerInfo{}, false, err
	}
	var item dockerInspect
	status, err := client.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(containerID)+"/json", nil, &item)
	if status == http.StatusNotFound {
		return ContainerInfo{}, false, nil
	}
	if err != nil {
		return ContainerInfo{}, false, err
	}
	return toContainerInfo(item), true, nil
}

func (r *DockerRuntime) FindByEnvID(ctx context.Context, host *model.LabHost, envID int64) ([]ContainerInfo, error) {
	client, err := r.client(host)
	if err != nil {
		return nil, err
	}
	filter, _ := json.Marshal(map[string][]string{"label": {fmt.Sprintf("lab_env_id=%d", envID)}})
	path := "/containers/json?all=1&filters=" + url.QueryEscape(string(filter))
	var items []dockerList
	if _, err := client.do(ctx, http.MethodGet, path, nil, &items); err != nil {
		return nil, err
	}
	infos := make([]ContainerInfo, 0, len(items))
	for _, item := range items {
		info := ContainerInfo{
			ID: item.ID, Status: item.State, Running: item.State == "running", Labels: item.Labels,
		}
		if len(item.Names) > 0 {
			info.Name = strings.TrimPrefix(item.Names[0], "/")
		}
		if network, ok := item.NetworkSettings.Networks["lab_net"]; ok {
			info.IP = network.IPAddress
		}
		infos = append(infos, info)
	}
	return infos, nil
}

func (r *DockerRuntime) Exec(ctx context.Context, host *model.LabHost, containerID string, cmd []string, stdin []byte) (int, string, error) {
	client, err := r.client(host)
	if err != nil {
		return 0, "", err
	}
	var created struct {
		ID string `json:"Id"`
	}
	createBody := map[string]any{
		"AttachStdin": true, "AttachStdout": true, "AttachStderr": true, "Tty": false, "Cmd": cmd,
	}
	if _, err := client.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(containerID)+"/exec", createBody, &created); err != nil {
		return 0, "", err
	}
	output, execErr := client.execStream(ctx, created.ID, stdin)
	var inspected struct {
		Running  bool `json:"Running"`
		ExitCode int  `json:"ExitCode"`
	}
	completed := false
	for i := 0; i < 100; i++ {
		if err := ctx.Err(); err != nil {
			return 0, output, err
		}
		if _, err := client.do(ctx, http.MethodGet, "/exec/"+url.PathEscape(created.ID)+"/json", nil, &inspected); err != nil {
			return 0, output, err
		}
		if !inspected.Running {
			completed = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !completed {
		return 0, output, context.DeadlineExceeded
	}
	if execErr != nil {
		return inspected.ExitCode, output, execErr
	}
	return inspected.ExitCode, output, nil
}

func (c *dockerConn) execStream(ctx context.Context, execID string, stdin []byte) (string, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	body := strings.NewReader(`{"Detach":false,"Tty":false}`)
	req, err := http.NewRequest(http.MethodPost, c.base+"/exec/"+url.PathEscape(execID)+"/start", body)
	if err != nil {
		return "", err
	}
	req.Host = c.hostHeader
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "tcp")
	req.ContentLength = int64(body.Len())
	if err := req.Write(conn); err != nil {
		return "", err
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, req)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		resp.Body.Close()
		return "", fmt.Errorf("exec 连接失败: %d %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if len(stdin) > 0 {
		if _, err := conn.Write(stdin); err != nil {
			return "", err
		}
	}
	if closer, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = closer.CloseWrite()
	}
	var output strings.Builder
	header := make([]byte, 8)
	for {
		if _, err := io.ReadFull(reader, header); err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				break
			}
			return output.String(), err
		}
		size := int(binary.BigEndian.Uint32(header[4:]))
		if size == 0 {
			continue
		}
		payload := make([]byte, size)
		if _, err := io.ReadFull(reader, payload); err != nil {
			return output.String(), err
		}
		output.Write(payload)
	}
	return output.String(), nil
}

func (r *DockerRuntime) CopyFiles(ctx context.Context, host *model.LabHost, containerID, destDir string, files map[string]string) error {
	client, err := r.client(host)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, content := range files {
		raw := []byte(content)
		if err := tw.WriteHeader(&tar.Header{
			Name: name, Mode: 0o644, Size: int64(len(raw)), ModTime: time.Now(),
		}); err != nil {
			return err
		}
		if _, err := tw.Write(raw); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	path := "/containers/" + url.PathEscape(containerID) + "/archive?path=" + url.QueryEscape(destDir)
	_, err = client.doRaw(ctx, http.MethodPut, path, &buf, "application/x-tar", nil)
	return err
}

// DockerGatewayTransport 通过网关容器执行目录准备、nginx -t、软链切换与版本探活。
type DockerGatewayTransport struct {
	runtime Runtime
}

// NewDockerGatewayTransport 构造网关传输实现。
func NewDockerGatewayTransport(runtime Runtime) *DockerGatewayTransport {
	return &DockerGatewayTransport{runtime: runtime}
}

func (t *DockerGatewayTransport) Prepare(ctx context.Context, host *model.LabHost, version int64, cfg StreamConfig) error {
	dir := fmt.Sprintf("%s/releases/v%d", host.GatewayConfDir, version)
	if code, out, err := t.runtime.Exec(ctx, host, host.GatewayContainer,
		[]string{"sh", "-c", "mkdir -p '" + dir + "'"}, nil); err != nil || code != 0 {
		return fmt.Errorf("创建网关版本目录失败: %v %s", err, out)
	}
	return t.runtime.CopyFiles(ctx, host, host.GatewayContainer, dir, map[string]string{
		"stream.conf":     cfg.Stream,
		"version.conf":    cfg.Version,
		"test_nginx.conf": cfg.Test,
	})
}

func (t *DockerGatewayTransport) Test(ctx context.Context, host *model.LabHost, version int64) error {
	configPath := fmt.Sprintf("%s/releases/v%d/test_nginx.conf", host.GatewayConfDir, version)
	code, out, err := t.runtime.Exec(ctx, host, host.GatewayContainer,
		[]string{"nginx", "-t", "-c", configPath}, nil)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("nginx -t 失败: %s", strings.TrimSpace(out))
	}
	return nil
}

func (t *DockerGatewayTransport) Activate(ctx context.Context, host *model.LabHost, version int64) error {
	release := fmt.Sprintf("%s/releases/v%d", host.GatewayConfDir, version)
	script := fmt.Sprintf("ln -sfn '%s' '%s/current.tmp' && mv -Tf '%s/current.tmp' '%s/current' && nginx -s reload",
		release, host.GatewayConfDir, host.GatewayConfDir, host.GatewayConfDir)
	code, out, err := t.runtime.Exec(ctx, host, host.GatewayContainer, []string{"sh", "-c", script}, nil)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("切换网关版本失败: %s", strings.TrimSpace(out))
	}
	return nil
}

func (t *DockerGatewayTransport) Probe(ctx context.Context, host *model.LabHost) (string, error) {
	code, out, err := t.runtime.Exec(ctx, host, host.GatewayContainer,
		[]string{"wget", "-T", "3", "-qO-", "http://127.0.0.1:18080/version"}, nil)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("网关探活退出码 %d", code)
	}
	return strings.TrimSpace(out), nil
}

func (t *DockerGatewayTransport) Cleanup(ctx context.Context, host *model.LabHost, keep int64) error {
	script := fmt.Sprintf("cd '%s/releases' 2>/dev/null && ls -1d v* 2>/dev/null | sort -t v -k2 -n | head -n -%d | xargs -r rm -rf",
		host.GatewayConfDir, keep)
	_, _, err := t.runtime.Exec(ctx, host, host.GatewayContainer, []string{"sh", "-c", script}, nil)
	return err
}
