package api_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"njudilab/internal/envprovider"
	"njudilab/internal/model"
)

type fakeEnvContainer struct {
	info        envprovider.ContainerInfo
	spec        envprovider.ContainerSpec
	result      string
	initialized bool
	password    string
}

type fakeEnvRuntime struct {
	mu         sync.Mutex
	containers map[string]*fakeEnvContainer
	used       map[string]bool
	nextID     int
	failRemove int
	pingErr    error
}

func newFakeEnvRuntime() *fakeEnvRuntime {
	return &fakeEnvRuntime{containers: map[string]*fakeEnvContainer{}, used: map[string]bool{}}
}

func (f *fakeEnvRuntime) Ping(context.Context, *model.LabHost) error { return f.pingErr }

func (f *fakeEnvRuntime) Create(_ context.Context, _ *model.LabHost, spec envprovider.ContainerSpec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var id string
	for {
		f.nextID++
		id = fmt.Sprintf("c%d", f.nextID)
		if !f.used[id] {
			break
		}
	}
	f.used[id] = true
	f.containers[id] = &fakeEnvContainer{
		info: envprovider.ContainerInfo{ID: id, Name: spec.Name, Status: "created",
			Labels: map[string]string{"lab_env_id": strconv.FormatInt(spec.EnvID, 10)}},
		spec: spec,
	}
	return id, nil
}

func (f *fakeEnvRuntime) Start(_ context.Context, _ *model.LabHost, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[id]
	if !ok {
		return errors.New("not found")
	}
	c.info.Running = true
	return nil
}

func (f *fakeEnvRuntime) Stop(_ context.Context, _ *model.LabHost, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[id]
	if !ok {
		return errors.New("not found")
	}
	c.info.Running = false
	return nil
}

func (f *fakeEnvRuntime) Remove(_ context.Context, _ *model.LabHost, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failRemove > 0 {
		f.failRemove--
		return errors.New("remove failed")
	}
	delete(f.containers, id)
	return nil
}

func (f *fakeEnvRuntime) Inspect(_ context.Context, _ *model.LabHost, id string) (envprovider.ContainerInfo, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[id]
	if !ok {
		return envprovider.ContainerInfo{}, false, nil
	}
	return c.info, true, nil
}

func (f *fakeEnvRuntime) FindByEnvID(_ context.Context, _ *model.LabHost, envID int64) ([]envprovider.ContainerInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	want := strconv.FormatInt(envID, 10)
	var infos []envprovider.ContainerInfo
	for _, c := range f.containers {
		if c.info.Labels["lab_env_id"] == want {
			infos = append(infos, c.info)
		}
	}
	return infos, nil
}

func (f *fakeEnvRuntime) Exec(_ context.Context, _ *model.LabHost, id string, cmd []string, stdin []byte) (int, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[id]
	if !ok {
		return 1, "not found", nil
	}
	if strings.Contains(cmd[len(cmd)-1], ".initialized") && !c.initialized {
		c.password = strings.TrimSpace(string(stdin))
		c.initialized = true
	}
	return 0, "", nil
}

func (f *fakeEnvRuntime) CopyFiles(context.Context, *model.LabHost, string, string, map[string]string) error {
	return nil
}

type fakeEnvTransport struct {
	mu       sync.Mutex
	current  map[int64]int64
	configs  map[int64]map[int64]envprovider.StreamConfig
	failTest bool
	probeErr error
}

func newFakeEnvTransport() *fakeEnvTransport {
	return &fakeEnvTransport{current: map[int64]int64{}, configs: map[int64]map[int64]envprovider.StreamConfig{}}
}

func (f *fakeEnvTransport) Prepare(_ context.Context, host *model.LabHost, version int64, cfg envprovider.StreamConfig) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.configs[host.ID] == nil {
		f.configs[host.ID] = map[int64]envprovider.StreamConfig{}
	}
	f.configs[host.ID][version] = cfg
	return nil
}

func (f *fakeEnvTransport) Test(context.Context, *model.LabHost, int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failTest {
		return errors.New("nginx -t failed")
	}
	return nil
}

func (f *fakeEnvTransport) Activate(_ context.Context, host *model.LabHost, version int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.current[host.ID] = version
	return nil
}

func (f *fakeEnvTransport) Probe(_ context.Context, host *model.LabHost) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.probeErr != nil {
		return "", f.probeErr
	}
	return fmt.Sprintf("v%d", f.current[host.ID]), nil
}

func (f *fakeEnvTransport) Cleanup(context.Context, *model.LabHost, int64) error { return nil }
