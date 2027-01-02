package server

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

type b04BlockingStore struct {
	*MongoGatewayStore
	onMarkOnline   func(AgentStatus)
	onMarkDispatch func(int64)
}

func (s *b04BlockingStore) CloseStore() error { return nil }

func (s *b04BlockingStore) MarkAgentOnline(status AgentStatus) error {
	if s.onMarkOnline != nil {
		s.onMarkOnline(status)
	}
	return s.MongoGatewayStore.MarkAgentOnline(status)
}

func (s *b04BlockingStore) MarkExecutionDispatched(id int64) error {
	if s.onMarkDispatch != nil {
		s.onMarkDispatch(id)
	}
	return s.MongoGatewayStore.MarkExecutionDispatched(id)
}

func TestB04RegisterDoesNotHoldGlobalLockDuringDBWait(t *testing.T) {
	store := openTestGatewayStore(t)
	defer store.Close()

	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })

	wrapped := &b04BlockingStore{
		MongoGatewayStore: store.MongoGatewayStore,
		onMarkOnline: func(status AgentStatus) {
			if status.Cluster == "c" && status.Instance == "a" {
				close(entered)
				<-release
			}
		},
	}

	registry, err := NewAgentRegistry(wrapped)
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	registry.allowOpenRegistration = true

	// Pre-register an unrelated target so Get has a live entry to return.
	other := newGatewayAgentSession("c", "b", "", "198.51.100.2:1", nil, nil)
	if err := registry.Register(other); err != nil {
		t.Fatalf("register other: %v", err)
	}

	regDone := make(chan error, 1)
	go func() {
		regDone <- registry.Register(newGatewayAgentSession("c", "a", "", "198.51.100.1:1", nil, nil))
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("Register did not reach MarkAgentOnline")
	}

	getDone := make(chan *GatewayAgent, 1)
	go func() {
		getDone <- registry.Get("c", "b")
	}()
	select {
	case got := <-getDone:
		if got != other {
			t.Fatalf("registry.Get(c, b) = %v, want %v", got, other)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("registry.Get blocked behind a database wait inside Register")
	}

	releaseOnce.Do(func() { close(release) })

	select {
	case err := <-regDone:
		if err != nil {
			t.Fatalf("register c/a after DB wait release: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("register did not complete after DB wait release")
	}
}

func TestB04BeginExecutionDoesNotHoldGlobalLocksDuringDBWait(t *testing.T) {
	store := openTestGatewayStore(t)
	defer store.Close()

	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })

	wrapped := &b04BlockingStore{
		MongoGatewayStore: store.MongoGatewayStore,
		onMarkDispatch: func(int64) {
			close(entered)
			<-release
		},
	}

	hub := NewGatewayHub(wrapped, GatewayHubOptions{AllowOpenAgentRegistration: true})
	defer hub.CloseTunnels()

	agentA := newGatewayAgentSession("c", "a", "", "198.51.100.1:1", nil, nil)
	agentB := newGatewayAgentSession("c", "b", "", "198.51.100.2:1", nil, nil)
	if err := hub.registry.Register(agentA); err != nil {
		t.Fatalf("register a: %v", err)
	}
	if err := hub.registry.Register(agentB); err != nil {
		t.Fatalf("register b: %v", err)
	}

	auditID, err := store.StartAudit(AuditEvent{
		UserID:         "u1",
		Cluster:        "c",
		Instance:       "a",
		Action:         ActionExec,
		Session:        "s1",
		CommandSummary: "echo ok",
		StartedAt:      time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("start audit: %v", err)
	}
	opID, _ := hub.client.registerActiveOperationForAgent(GatewayActiveOperation{
		AuditID:  auditID,
		Resource: "session-mutation:s1",
		UserID:   "u1",
		Cluster:  "c",
		Instance: "a",
		Action:   ActionExec,
		Session:  "s1",
		Kind:     "rpc",
	}, func() {}, agentA)
	defer hub.client.finishActiveOperation(opID)

	beginDone := make(chan error, 1)
	go func() {
		beginDone <- hub.client.beginExecution(agentA, opID, auditID)
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("beginExecution did not reach MarkExecutionDispatched")
	}

	// Neither registry.mu nor activeOpsMu may be held while MarkExecutionDispatched waits.
	checkDone := make(chan struct{})
	go func() {
		_ = hub.registry.Get("c", "b")
		_ = hub.client.listActiveOperations()
		close(checkDone)
	}()
	select {
	case <-checkDone:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("registry.Get or listActiveOperations blocked behind beginExecution DB wait")
	}

	releaseOnce.Do(func() { close(release) })

	select {
	case err := <-beginDone:
		if err != nil {
			t.Fatalf("beginExecution after DB wait release: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("beginExecution did not complete after DB wait release")
	}
}

func TestB04BeginExecutionDetectsReplacedAgentDuringDBWrite(t *testing.T) {
	store := openTestGatewayStore(t)
	defer store.Close()

	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })

	wrapped := &b04BlockingStore{
		MongoGatewayStore: store.MongoGatewayStore,
		onMarkDispatch: func(int64) {
			close(entered)
			<-release
		},
	}

	hub := NewGatewayHub(wrapped, GatewayHubOptions{AllowOpenAgentRegistration: true})
	defer hub.CloseTunnels()

	agent1 := newGatewayAgentSession("c", "a", "", "198.51.100.1:1", nil, nil)
	if err := hub.registry.Register(agent1); err != nil {
		t.Fatalf("register agent1: %v", err)
	}
	auditID, err := store.StartAudit(AuditEvent{
		UserID:    "u1",
		Cluster:   "c",
		Instance:  "a",
		Action:    ActionExec,
		Session:   "s1",
		StartedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("start audit: %v", err)
	}
	opID, _ := hub.client.registerActiveOperationForAgent(GatewayActiveOperation{
		AuditID:  auditID,
		Resource: "session-mutation:s1",
		UserID:   "u1",
		Cluster:  "c",
		Instance: "a",
		Action:   ActionExec,
		Session:  "s1",
		Kind:     "rpc",
	}, func() {}, agent1)
	defer hub.client.finishActiveOperation(opID)

	beginDone := make(chan error, 1)
	go func() {
		beginDone <- hub.client.beginExecution(agent1, opID, auditID)
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("beginExecution did not reach MarkExecutionDispatched")
	}

	// Unregister agent1 from memory while beginExecution is waiting on the store write.
	hub.registry.mu.Lock()
	delete(hub.registry.sessions, agent1.Key)
	hub.registry.mu.Unlock()

	releaseOnce.Do(func() { close(release) })

	select {
	case err := <-beginDone:
		if !errors.Is(err, errGatewayAgentDisconnected) {
			t.Fatalf("beginExecution error = %v, want %v", err, errGatewayAgentDisconnected)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("beginExecution did not return")
	}
}

func TestB04ConcurrentRegisterSameTargetSerializesGenerations(t *testing.T) {
	store := openTestGatewayStore(t)
	defer store.Close()

	registry, err := NewAgentRegistry(store)
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	registry.allowOpenRegistration = true

	const n = 10
	agents := make([]*GatewayAgent, n)
	for i := 0; i < n; i++ {
		agents[i] = newGatewayAgentSession("prod", "a1", "", fmt.Sprintf("198.51.100.%d:1", i+1), nil, nil)
	}

	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(a *GatewayAgent) {
			defer wg.Done()
			if err := registry.Register(a); err != nil {
				errs <- err
			}
		}(agents[i])
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent register error: %v", err)
	}

	seenGen := make(map[uint64]bool, n)
	var maxGen uint64
	var lastAgent *GatewayAgent
	for _, a := range agents {
		if seenGen[a.Generation] {
			t.Fatalf("duplicate generation %d", a.Generation)
		}
		seenGen[a.Generation] = true
		if a.Generation > maxGen {
			maxGen = a.Generation
			lastAgent = a
		}
	}
	if maxGen != n {
		t.Fatalf("max generation = %d, want %d", maxGen, n)
	}
	if cur := registry.Get("prod", "a1"); cur != lastAgent {
		t.Fatalf("active session generation = %d, want %d", cur.Generation, lastAgent.Generation)
	}
}

func TestB04FlushHeartbeatsContextBatchesUpdates(t *testing.T) {
	store := openTestGatewayStore(t)
	defer store.Close()

	registry, err := NewAgentRegistry(store)
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	registry.allowOpenRegistration = true

	const count = 25
	future := time.Now().UTC().Add(5 * time.Minute).Truncate(time.Millisecond)
	for i := 0; i < count; i++ {
		a := newGatewayAgentSession("batch", fmt.Sprintf("node-%02d", i), "", "198.51.100.1:1", nil, nil)
		if err := registry.Register(a); err != nil {
			t.Fatalf("register %d: %v", i, err)
		}
		a.touchMemory(future)
	}

	if err := registry.FlushHeartbeatsContext(context.Background()); err != nil {
		t.Fatalf("FlushHeartbeatsContext: %v", err)
	}

	statuses, err := store.ListAgentStatus()
	if err != nil {
		t.Fatalf("ListAgentStatus: %v", err)
	}
	if len(statuses) != count {
		t.Fatalf("status count = %d, want %d", len(statuses), count)
	}
	for _, st := range statuses {
		if !st.LastSeen.Equal(future) {
			t.Fatalf("%s/%s last_seen = %s, want %s", st.Cluster, st.Instance, st.LastSeen, future)
		}
	}
}
