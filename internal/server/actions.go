package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/auth"
	"github.com/Secret-Forest-Production/serverpulse/internal/collector"
)

// Actor runs a container action on the local node.
type Actor interface {
	Act(ctx context.Context, ref string, action pulsev1.ContainerActionType, stopTimeout time.Duration) (*pulsev1.Container, pulsev1.ContainerState, error)
}

// Router returns a client for another node (a master's worker), authenticated
// with the cluster token, so node-scoped calls can be proxied (§6.2).
type Router interface {
	Route(nodeID string) (pulsev1.PulseServiceClient, bool)
}

func (s *Server) ContainerAction(ctx context.Context, req *pulsev1.ContainerActionRequest) (*pulsev1.ContainerActionResponse, error) {
	if req.GetNodeId() == "" || req.GetContainerId() == "" {
		return nil, status.Error(codes.InvalidArgument, "node_id and container_id are required")
	}
	verb := actionVerb(req.GetAction())
	if verb == "" {
		return nil, status.Error(codes.InvalidArgument, "action must be start, stop or restart")
	}
	if !s.opts.ActionsEnabled {
		s.audit(ctx, req, "", status.Error(codes.PermissionDenied, "read_only"))
		return nil, status.Errorf(codes.PermissionDenied, "container actions are disabled on %s (actions.read_only)", s.opts.NodeID)
	}

	if req.GetNodeId() != s.opts.NodeID {
		return s.proxyAction(ctx, req)
	}
	if s.opts.Actor == nil {
		return nil, status.Error(codes.FailedPrecondition, collector.ErrNoController.Error())
	}

	c, newState, err := s.opts.Actor.Act(ctx, req.GetContainerId(), req.GetAction(), s.opts.StopTimeout)
	err = actionStatus(err)
	s.audit(ctx, req, c.GetName(), err)
	if err != nil {
		return nil, err
	}
	return &pulsev1.ContainerActionResponse{
		RequestId: req.GetRequestId(),
		NewState:  newState,
		Message:   fmt.Sprintf("%s %s on %s", pastTense(verb), c.GetName(), s.opts.NodeID),
	}, nil
}

// proxyAction forwards an action for another node to that node's agent.
// Both sides write an audit record: the master with the user's token name,
// the worker with "cluster".
func (s *Server) proxyAction(ctx context.Context, req *pulsev1.ContainerActionRequest) (*pulsev1.ContainerActionResponse, error) {
	if s.opts.Router == nil {
		return nil, status.Errorf(codes.NotFound, "unknown node %q", req.GetNodeId())
	}
	c, ok := s.opts.Router.Route(req.GetNodeId())
	if !ok {
		return nil, status.Errorf(codes.NotFound, "unknown node %q", req.GetNodeId())
	}
	// ctx carries the caller's deadline, so the worker gets what is left of it.
	resp, err := c.ContainerAction(ctx, req)
	if err != nil {
		if _, isStatus := status.FromError(err); !isStatus {
			err = status.Errorf(codes.Unavailable, "worker %s: %v", req.GetNodeId(), err)
		}
	}
	s.audit(ctx, req, req.GetContainerId(), err)
	return resp, err
}

// actionStatus maps collector errors to gRPC codes (PRD §5.3).
func actionStatus(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, collector.ErrContainerNotFound), errors.Is(err, collector.ErrAmbiguous):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, collector.ErrProtected):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, collector.ErrNoController):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, err.Error())
	default:
		return status.Error(codes.Internal, err.Error())
	}
}

func (s *Server) audit(ctx context.Context, req *pulsev1.ContainerActionRequest, container string, err error) {
	id, _ := auth.FromContext(ctx)
	if container == "" {
		container = req.GetContainerId()
	}
	attrs := []any{
		"event", "container_action",
		"token", id.Name,
		"node", req.GetNodeId(),
		"container", container,
		"action", actionVerb(req.GetAction()),
		"request_id", req.GetRequestId(),
		"proxied", req.GetNodeId() != s.opts.NodeID,
	}
	if err != nil {
		s.opts.Audit.Warn("audit", append(attrs, "result", "error", "error", status.Convert(err).Message())...)
		return
	}
	s.opts.Audit.Info("audit", append(attrs, "result", "ok")...)
}

func actionVerb(a pulsev1.ContainerActionType) string {
	switch a {
	case pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_START:
		return "start"
	case pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_STOP:
		return "stop"
	case pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_RESTART:
		return "restart"
	default:
		return ""
	}
}

func pastTense(verb string) string {
	switch verb {
	case "stop":
		return "stopped"
	default:
		return strings.TrimSuffix(verb, "e") + "ed" // started, restarted
	}
}
