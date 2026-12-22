package plugin

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	api "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"

	"github.com/Project-HAMi/nvidia-jetson-device-plugin/internal/node"
)

type fakeManager struct {
	mu           sync.Mutex
	unhealthy    []string
	unhealthyErr error
	allocErr     error
	checkErr     error
}

func (f *fakeManager) Allocate(context.Context, node.Batch) ([]node.Lease, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.allocErr != nil {
		return nil, f.allocErr
	}
	return []node.Lease{{Generation: "0123456789abcdef01234567", LimitMiB: 1}}, nil
}

func (f *fakeManager) Check(context.Context, string, []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checkErr
}

func (f *fakeManager) Unhealthy(context.Context, string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unhealthyErr != nil {
		return nil, f.unhealthyErr
	}
	return slices.Clone(f.unhealthy), nil
}

func (f *fakeManager) setUnhealthy(ids []string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unhealthy = slices.Clone(ids)
	f.unhealthyErr = err
}

type fakeWatchStream struct {
	grpc.ServerStream
	ctx  context.Context
	sent chan *api.ListAndWatchResponse
}

func (s *fakeWatchStream) Context() context.Context { return s.ctx }

func (s *fakeWatchStream) Send(resp *api.ListAndWatchResponse) error {
	select {
	case s.sent <- resp:
		return nil
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

func unhealthyFromResponse(resp *api.ListAndWatchResponse) []string {
	var ids []string
	for _, dev := range resp.Devices {
		if dev.Health != api.Healthy {
			ids = append(ids, dev.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

func newTestService(t *testing.T, mgr allocator, pollInterval time.Duration) *Service {
	t.Helper()
	svc, err := New(Options{
		Resource:      "example.test/gpumem",
		Capacity:      4,
		HookLibrary:   "/opt/hook.so",
		KubeletSocket: "/tmp/kubelet.sock",
		PluginSocket:  "/tmp/plugin.sock",
	}, mgr)
	if err != nil {
		t.Fatal(err)
	}
	svc.pollInterval = pollInterval
	return svc
}

func nextUpdate(t *testing.T, stream *fakeWatchStream, timeout time.Duration) []string {
	t.Helper()
	select {
	case resp := <-stream.sent:
		if len(resp.Devices) != 4 {
			t.Fatalf("device count = %d, want 4", len(resp.Devices))
		}
		return unhealthyFromResponse(resp)
	case <-time.After(timeout):
		t.Fatalf("timed out after %v waiting for ListAndWatch update", timeout)
		return nil
	}
}

func expectNoUpdate(t *testing.T, stream *fakeWatchStream, wait time.Duration) {
	t.Helper()
	select {
	case resp := <-stream.sent:
		t.Fatalf("unexpected ListAndWatch update: %v", unhealthyFromResponse(resp))
	case <-time.After(wait):
	}
}

func TestListAndWatchColdStartConservativeUnhealthy(t *testing.T) {
	mgr := &fakeManager{unhealthyErr: errors.New("manager not started yet")}
	svc := newTestService(t, mgr, 15*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := &fakeWatchStream{ctx: ctx, sent: make(chan *api.ListAndWatchResponse, 8)}
	done := make(chan error, 1)
	go func() { done <- svc.ListAndWatch(&api.Empty{}, stream) }()

	// Cold start with unreachable manager must conservatively report all devices unhealthy.
	all := []string{"mem-000001", "mem-000002", "mem-000003", "mem-000004"}
	if got := nextUpdate(t, stream, time.Second); !slices.Equal(got, all) {
		t.Fatalf("cold-start unhealthy = %v, want %v", got, all)
	}
	expectNoUpdate(t, stream, 50*time.Millisecond)

	// Once manager becomes reachable with an empty unhealthy set, transition to all healthy.
	mgr.setUnhealthy(nil, nil)
	if got := nextUpdate(t, stream, time.Second); len(got) != 0 {
		t.Fatalf("after manager ready unhealthy = %v, want empty", got)
	}
	expectNoUpdate(t, stream, 50*time.Millisecond)

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("ListAndWatch error: %v", err)
	}
}

func TestListAndWatchPollingAndManagerOutage(t *testing.T) {
	mgr := &fakeManager{unhealthy: []string{"mem-000002", "unknown-id"}}
	svc := newTestService(t, mgr, 15*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := &fakeWatchStream{ctx: ctx, sent: make(chan *api.ListAndWatchResponse, 8)}
	done := make(chan error, 1)
	go func() { done <- svc.ListAndWatch(&api.Empty{}, stream) }()

	if got := nextUpdate(t, stream, time.Second); !slices.Equal(got, []string{"mem-000002"}) {
		t.Fatalf("initial unhealthy = %v, want [mem-000002]", got)
	}

	// Outage on the same stream preserves last state without duplicate frames.
	mgr.setUnhealthy(nil, errors.New("manager restarting"))
	expectNoUpdate(t, stream, 60*time.Millisecond)

	// Recovery with cleared IDs updates stream once.
	mgr.setUnhealthy(nil, nil)
	if got := nextUpdate(t, stream, time.Second); len(got) != 0 {
		t.Fatalf("after cleanup unhealthy = %v, want empty", got)
	}
	expectNoUpdate(t, stream, 50*time.Millisecond)

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("ListAndWatch error: %v", err)
	}
}

func TestListAndWatchReconnectPreservesQuarantinedSnapshot(t *testing.T) {
	mgr := &fakeManager{unhealthy: []string{"mem-000002"}}
	svc := newTestService(t, mgr, 15*time.Millisecond)

	// First stream establishes a trusted snapshot containing mem-000002.
	ctx1, cancel1 := context.WithCancel(context.Background())
	stream1 := &fakeWatchStream{ctx: ctx1, sent: make(chan *api.ListAndWatchResponse, 8)}
	done1 := make(chan error, 1)
	go func() { done1 <- svc.ListAndWatch(&api.Empty{}, stream1) }()
	if got := nextUpdate(t, stream1, time.Second); !slices.Equal(got, []string{"mem-000002"}) {
		t.Fatalf("stream1 initial unhealthy = %v, want [mem-000002]", got)
	}
	cancel1()
	if err := <-done1; err != nil {
		t.Fatalf("stream1 error: %v", err)
	}

	// Manager becomes unreachable before stream2 connects on the same Service.
	mgr.setUnhealthy(nil, errors.New("manager unreachable"))
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	stream2 := &fakeWatchStream{ctx: ctx2, sent: make(chan *api.ListAndWatchResponse, 8)}
	done2 := make(chan error, 1)
	go func() { done2 <- svc.ListAndWatch(&api.Empty{}, stream2) }()

	// Stream2 must reuse the last trusted snapshot instead of resetting to empty.
	if got := nextUpdate(t, stream2, time.Second); !slices.Equal(got, []string{"mem-000002"}) {
		t.Fatalf("stream2 reconnect unhealthy = %v, want [mem-000002]", got)
	}
	expectNoUpdate(t, stream2, 50*time.Millisecond)

	// Recovery with same snapshot sends no duplicate; recovery with empty clears quarantine.
	mgr.setUnhealthy([]string{"mem-000002"}, nil)
	expectNoUpdate(t, stream2, 50*time.Millisecond)
	mgr.setUnhealthy(nil, nil)
	if got := nextUpdate(t, stream2, time.Second); len(got) != 0 {
		t.Fatalf("stream2 after manager cleanup = %v, want empty", got)
	}

	cancel2()
	if err := <-done2; err != nil {
		t.Fatalf("stream2 error: %v", err)
	}
}

func TestListAndWatchAllocateErrorNotifiesImmediately(t *testing.T) {
	mgr := &fakeManager{}
	// Long poll interval configured BEFORE starting ListAndWatch so only notifyHealth can trigger refresh.
	svc := newTestService(t, mgr, time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := &fakeWatchStream{ctx: ctx, sent: make(chan *api.ListAndWatchResponse, 8)}
	done := make(chan error, 1)
	go func() { done <- svc.ListAndWatch(&api.Empty{}, stream) }()

	if got := nextUpdate(t, stream, time.Second); len(got) != 0 {
		t.Fatalf("initial unhealthy = %v, want empty", got)
	}

	mgr.mu.Lock()
	mgr.allocErr = errors.New("device already reserved")
	mgr.unhealthy = []string{"mem-000001", "mem-000004"}
	mgr.mu.Unlock()
	if _, err := svc.Allocate(ctx, &api.AllocateRequest{
		ContainerRequests: []*api.ContainerAllocateRequest{{DevicesIDs: []string{"mem-000001"}}},
	}); err == nil {
		t.Fatal("expected Allocate error")
	}

	if got := nextUpdate(t, stream, 250*time.Millisecond); !slices.Equal(got, []string{"mem-000001", "mem-000004"}) {
		t.Fatalf("after Allocate error unhealthy = %v, want [mem-000001 mem-000004]", got)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("ListAndWatch error: %v", err)
	}
}

func TestListAndWatchPreStartErrorNotifiesImmediately(t *testing.T) {
	mgr := &fakeManager{}
	// Long poll interval configured BEFORE starting ListAndWatch so only notifyHealth can trigger refresh.
	svc := newTestService(t, mgr, time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := &fakeWatchStream{ctx: ctx, sent: make(chan *api.ListAndWatchResponse, 8)}
	done := make(chan error, 1)
	go func() { done <- svc.ListAndWatch(&api.Empty{}, stream) }()

	if got := nextUpdate(t, stream, time.Second); len(got) != 0 {
		t.Fatalf("initial unhealthy = %v, want empty", got)
	}

	mgr.mu.Lock()
	mgr.checkErr = errors.New("MPS server dead")
	mgr.unhealthy = []string{"mem-000003"}
	mgr.mu.Unlock()
	if _, err := svc.PreStartContainer(ctx, &api.PreStartContainerRequest{
		DevicesIDs: []string{"mem-000003"},
	}); err == nil {
		t.Fatal("expected PreStartContainer error")
	}

	if got := nextUpdate(t, stream, 250*time.Millisecond); !slices.Equal(got, []string{"mem-000003"}) {
		t.Fatalf("after PreStartContainer error unhealthy = %v, want [mem-000003]", got)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("ListAndWatch error: %v", err)
	}
}
