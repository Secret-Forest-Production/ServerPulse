package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/collector"
)

type fakeActor struct {
	err   error
	calls []string
}

func (f *fakeActor) Act(_ context.Context, ref string, action pulsev1.ContainerActionType, stop time.Duration) (*pulsev1.Container, pulsev1.ContainerState, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s %s %s", actionVerb(action), ref, stop))
	c := &pulsev1.Container{Id: "abc123", Name: ref}
	if f.err != nil {
		return c, pulsev1.ContainerState_CONTAINER_STATE_RUNNING, f.err
	}
	return c, pulsev1.ContainerState_CONTAINER_STATE_RUNNING, nil
}

// fakeWorker embeds the interface so it only needs the one method used.
type fakeWorker struct {
	pulsev1.PulseServiceClient
	got *pulsev1.ContainerActionRequest
	err error
}

func (f *fakeWorker) ContainerAction(_ context.Context, req *pulsev1.ContainerActionRequest, _ ...grpc.CallOption) (*pulsev1.ContainerActionResponse, error) {
	f.got = req
	if f.err != nil {
		return nil, f.err
	}
	return &pulsev1.ContainerActionResponse{RequestId: req.GetRequestId(), Message: "restarted on worker"}, nil
}

type fakeRouter map[string]pulsev1.PulseServiceClient

func (r fakeRouter) Route(id string) (pulsev1.PulseServiceClient, bool) {
	c, ok := r[id]
	return c, ok
}

func newActionServer(actor Actor, router Router, readOnly bool) (*Server, *bytes.Buffer) {
	var audit bytes.Buffer
	s := New(Options{
		NodeID:         "stb-1",
		ActionsEnabled: !readOnly,
		Actor:          actor,
		Router:         router,
		StopTimeout:    7 * time.Second,
		Audit:          slog.New(slog.NewTextHandler(&audit, nil)),
	}, LocalCluster{})
	return s, &audit
}

func restart(node, container string) *pulsev1.ContainerActionRequest {
	return &pulsev1.ContainerActionRequest{NodeId: node, ContainerId: container, RequestId: "req-1",
		Action: pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_RESTART}
}

func TestContainerActionLocal(t *testing.T) {
	actor := &fakeActor{}
	s, audit := newActionServer(actor, nil, false)
	resp, err := s.ContainerAction(context.Background(), restart("stb-1", "immich-postgres"))
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetRequestId() != "req-1" || resp.GetNewState() != pulsev1.ContainerState_CONTAINER_STATE_RUNNING ||
		!strings.Contains(resp.GetMessage(), "restarted immich-postgres") {
		t.Fatalf("resp = %+v", resp)
	}
	if len(actor.calls) != 1 || actor.calls[0] != "restart immich-postgres 7s" {
		t.Fatalf("calls = %v", actor.calls)
	}
	for _, want := range []string{"container_action", "container=immich-postgres", "action=restart", "result=ok", "request_id=req-1"} {
		if !strings.Contains(audit.String(), want) {
			t.Errorf("audit missing %q: %s", want, audit)
		}
	}
}

func TestContainerActionErrorsMapToCodes(t *testing.T) {
	cases := []struct {
		err  error
		code codes.Code
	}{
		{fmt.Errorf("%w: x", collector.ErrContainerNotFound), codes.NotFound},
		{fmt.Errorf("%w: x", collector.ErrAmbiguous), codes.NotFound},
		{fmt.Errorf("%w: tailscale", collector.ErrProtected), codes.PermissionDenied},
		{errors.New("docker exploded"), codes.Internal},
	}
	for _, c := range cases {
		s, audit := newActionServer(&fakeActor{err: c.err}, nil, false)
		_, err := s.ContainerAction(context.Background(), restart("stb-1", "x"))
		if status.Code(err) != c.code {
			t.Errorf("%v → %v, want %v", c.err, status.Code(err), c.code)
		}
		if !strings.Contains(audit.String(), "result=error") {
			t.Errorf("failed action should be audited: %s", audit)
		}
	}
}

func TestContainerActionValidationAndReadOnly(t *testing.T) {
	s, _ := newActionServer(&fakeActor{}, nil, false)
	_, err := s.ContainerAction(context.Background(), &pulsev1.ContainerActionRequest{NodeId: "stb-1", ContainerId: "x"})
	wantCode(t, err, codes.InvalidArgument)

	ro, audit := newActionServer(&fakeActor{}, nil, true)
	_, err = ro.ContainerAction(context.Background(), restart("stb-1", "x"))
	wantCode(t, err, codes.PermissionDenied)
	if !strings.Contains(audit.String(), "read_only") {
		t.Errorf("read_only refusal should be audited: %s", audit)
	}

	noDocker, _ := newActionServer(nil, nil, false)
	_, err = noDocker.ContainerAction(context.Background(), restart("stb-1", "x"))
	wantCode(t, err, codes.FailedPrecondition)
}

func TestContainerActionProxiesToWorker(t *testing.T) {
	w := &fakeWorker{}
	actor := &fakeActor{}
	s, audit := newActionServer(actor, fakeRouter{"stb-2": w}, false)

	resp, err := s.ContainerAction(context.Background(), restart("stb-2", "redis"))
	if err != nil {
		t.Fatal(err)
	}
	if w.got.GetContainerId() != "redis" || resp.GetMessage() != "restarted on worker" {
		t.Fatalf("not proxied: got %+v resp %+v", w.got, resp)
	}
	if len(actor.calls) != 0 {
		t.Fatal("a proxied action must not run locally")
	}
	if !strings.Contains(audit.String(), "proxied=true") {
		t.Errorf("master should audit proxied actions: %s", audit)
	}

	_, err = s.ContainerAction(context.Background(), restart("stb-9", "redis"))
	wantCode(t, err, codes.NotFound)

	down, _ := newActionServer(actor, fakeRouter{"stb-2": &fakeWorker{err: errors.New("connection refused")}}, false)
	_, err = down.ContainerAction(context.Background(), restart("stb-2", "redis"))
	wantCode(t, err, codes.Unavailable)

	worker, _ := newActionServer(actor, nil, false)
	_, err = worker.ContainerAction(context.Background(), restart("stb-2", "redis"))
	wantCode(t, err, codes.NotFound)
}
