package healthcheck

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/config"
)

// HealResult is returned by TriggerHeal.
type HealResult struct {
	Status       *pulsev1.HealthCheckStatus
	ActionsTaken []string
	Message      string
}

// Engine is the auto-heal & hardware disk guard state machine.
type Engine struct {
	cfg     config.HealthCheckConfig
	probe   SystemProbe
	recheck func() // store.Recheck
	refresh func() // col.Docker.Refresh (may be nil when Docker disabled)
	audit   *slog.Logger

	holder StatusHolder

	mu            sync.Mutex
	state         pulsev1.HealState
	attempts      uint32
	healthySince  time.Time // zero = not yet healthy
	lastHealAt    time.Time
	lastIssue     string
	lastAction    string
	hardwareFault bool

	running   atomic.Bool
	triggerCh chan healTrigger
}

type healTrigger struct {
	dryRun    bool
	requestID string
	resultCh  chan HealResult
}

// New creates an Engine. If cfg.Enabled is false, Run() returns immediately
// and TriggerHeal still works for a manual one-shot check.
func New(
	cfg config.HealthCheckConfig,
	probe SystemProbe,
	recheck func(),
	refresh func(),
	audit *slog.Logger,
) *Engine {
	if cfg.MaxAttempts < 1 {
		cfg.MaxAttempts = 1
	}
	if audit == nil {
		audit = slog.Default()
	}
	return &Engine{
		cfg:       cfg,
		probe:     probe,
		recheck:   recheck,
		refresh:   refresh,
		audit:     audit,
		state:     pulsev1.HealState_HEAL_STATE_HEALTHY,
		triggerCh: make(chan healTrigger, 1),
	}
}

// Status returns a snapshot for embedding in NodeSnapshot. Never nil.
func (e *Engine) Status() *pulsev1.HealthCheckStatus {
	if s := e.holder.Status(); s != nil {
		return s
	}
	return &pulsev1.HealthCheckStatus{
		State:       pulsev1.HealState_HEAL_STATE_HEALTHY,
		MaxAttempts: uint32(e.cfg.MaxAttempts),
	}
}

// Run is the background goroutine. Call as: go engine.Run(ctx).
func (e *Engine) Run(ctx context.Context) {
	if !e.cfg.Enabled {
		return
	}
	e.running.Store(true)
	defer e.running.Store(false)

	log := e.audit.With("component", "healthcheck")
	log.Info("healthcheck engine started",
		"interval", e.cfg.Interval.D(),
		"mounts", len(e.cfg.Mounts),
		"max_attempts", e.cfg.MaxAttempts,
	)

	select {
	case <-ctx.Done():
		return
	case <-time.After(e.cfg.StartupDelay.D()):
	}

	ticker := time.NewTicker(e.cfg.Interval.D())
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case trig := <-e.triggerCh:
			result := e.runCycle(ctx, trig.dryRun, trig.requestID, log)
			if trig.resultCh != nil {
				trig.resultCh <- result
			}
		case <-ticker.C:
			e.runCycle(ctx, false, "", log)
		}
	}
}

// TriggerHeal manually triggers a heal cycle, resetting LATCHED_FAULT first.
// Blocks until the cycle finishes (or ctx is cancelled).
func (e *Engine) TriggerHeal(ctx context.Context, dryRun bool, requestID string) HealResult {
	resultCh := make(chan HealResult, 1)
	trig := healTrigger{dryRun: dryRun, requestID: requestID, resultCh: resultCh}

	e.mu.Lock()
	e.state = pulsev1.HealState_HEAL_STATE_HEALTHY
	e.attempts = 0
	e.hardwareFault = false
	e.mu.Unlock()

	if !e.running.Load() {
		return e.runCycle(ctx, dryRun, requestID, e.audit.With("component", "healthcheck"))
	}

	select {
	case e.triggerCh <- trig:
	default:
		return e.runCycle(ctx, dryRun, requestID, e.audit.With("component", "healthcheck"))
	}

	select {
	case result := <-resultCh:
		return result
	case <-ctx.Done():
		return HealResult{
			Status:  e.Status(),
			Message: "context cancelled while waiting for heal result",
		}
	}
}

func (e *Engine) runCycle(ctx context.Context, dryRun bool, requestID string, log *slog.Logger) HealResult {
	var actions []string

	e.mu.Lock()
	currentState := e.state
	e.mu.Unlock()

	if currentState == pulsev1.HealState_HEAL_STATE_LATCHED_FAULT {
		e.publishStatus()
		return HealResult{
			Status:  e.Status(),
			Message: "engine is LATCHED_FAULT; use manual heal to reset",
		}
	}

	allHealthy := true
	var firstIssue string
	var hardwareFault bool

	for _, mt := range e.cfg.Mounts {
		if mt.DeviceHint != "" {
			exists, err := e.probe.DeviceExists(mt.DeviceHint)
			if err != nil {
				log.Warn("device existence check error", "hint", mt.DeviceHint, "err", err)
			}
			if !exists {
				issue := "device not found: " + mt.DeviceHint + " (ENODEV)"
				log.Warn("hardware fault: block device missing", "path", mt.Path, "hint", mt.DeviceHint, "request_id", requestID)
				hardwareFault = true
				allHealthy = false
				if firstIssue == "" {
					firstIssue = issue
				}
				continue
			}
		}

		ctxT, cancel := context.WithTimeout(ctx, e.cfg.CommandTimeout.D())
		info, err := e.probe.CheckMount(ctxT, mt.Path, mt.MarkerFile)
		cancel()

		if err != nil {
			log.Warn("mount check error", "path", mt.Path, "err", err)
			allHealthy = false
			if firstIssue == "" {
				firstIssue = "mount check " + mt.Path + ": " + err.Error()
			}
			continue
		}

		if info.HardwareFault || info.IOError || info.ReadOnly {
			issue := "hardware fault on " + mt.Path
			if info.ReadOnly {
				issue = "filesystem remounted read-only: " + mt.Path
			} else if info.IOError {
				issue = "I/O error on " + mt.Path + " (EIO)"
			}
			log.Warn("hardware fault detected", "path", mt.Path,
				"read_only", info.ReadOnly, "io_error", info.IOError,
				"request_id", requestID,
			)
			hardwareFault = true
			allHealthy = false
			if firstIssue == "" {
				firstIssue = issue
			}
			continue
		}

		if info.Mounted {
			continue
		}

		if firstIssue == "" {
			firstIssue = "disk not mounted: " + mt.Path
		}

		if hardwareFault {
			allHealthy = false
			continue
		}

		if dryRun {
			allHealthy = false
			actions = append(actions, "[dry-run] would mount: "+mt.Path)
			continue
		}

		e.mu.Lock()
		e.state = pulsev1.HealState_HEAL_STATE_DEGRADED
		e.mu.Unlock()

		log.Info("attempting mount", "path", mt.Path, "request_id", requestID,
			slog.String("component", "audit"))

		ctxT2, cancel2 := context.WithTimeout(ctx, e.cfg.CommandTimeout.D())
		mountErr := e.probe.Mount(ctxT2, mt.Path)
		cancel2()

		if mountErr != nil {
			allHealthy = false
			log.Warn("mount failed", "path", mt.Path, "err", mountErr, "request_id", requestID)
			actions = append(actions, "mount "+mt.Path+": FAILED: "+mountErr.Error())
			continue
		}

		actions = append(actions, "mount "+mt.Path+": ok")
		log.Info("mount succeeded", "path", mt.Path, "request_id", requestID,
			slog.String("component", "audit"))

		if e.recheck != nil {
			e.recheck()
			actions = append(actions, "storage.recheck: ok")
		}
	}

	if e.cfg.AutoRestartDocker && !hardwareFault {
		ctxT, cancel := context.WithTimeout(ctx, e.cfg.CommandTimeout.D())
		dockerOK, err := e.probe.IsDockerActive(ctxT, e.cfg.DockerService)
		cancel()

		if err != nil {
			log.Warn("docker active check error", "err", err)
		}
		if err == nil && !dockerOK {
			allHealthy = false
			if firstIssue == "" {
				firstIssue = "docker service not active: " + e.cfg.DockerService
			}

			if !dryRun {
				e.mu.Lock()
				e.state = pulsev1.HealState_HEAL_STATE_DEGRADED
				e.mu.Unlock()

				log.Info("restarting docker", "unit", e.cfg.DockerService, "request_id", requestID,
					slog.String("component", "audit"))

				ctxT2, cancel2 := context.WithTimeout(ctx, e.cfg.CommandTimeout.D())
				restartErr := e.probe.RestartDocker(ctxT2, e.cfg.DockerService)
				cancel2()

				if restartErr != nil {
					log.Warn("docker restart failed", "err", restartErr, "request_id", requestID)
					actions = append(actions, "docker_restart: FAILED: "+restartErr.Error())
				} else {
					actions = append(actions, "docker_restart: ok")
					log.Info("docker restarted", "unit", e.cfg.DockerService, "request_id", requestID,
						slog.String("component", "audit"))
					if e.refresh != nil {
						e.refresh()
						actions = append(actions, "docker.refresh: ok")
					}
				}
			} else {
				actions = append(actions, "[dry-run] would restart docker: "+e.cfg.DockerService)
			}
		}
	}

	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()

	if hardwareFault {
		e.state = pulsev1.HealState_HEAL_STATE_LATCHED_FAULT
		e.hardwareFault = true
		e.lastIssue = firstIssue
		e.lastAction = "latched (hardware fault)"
		if requestID != "" {
			log.Error("LATCHED_FAULT due to hardware fault",
				"issue", firstIssue, "request_id", requestID,
				slog.String("component", "audit"),
			)
		}
	} else if !allHealthy && !dryRun {
		e.attempts++
		e.lastIssue = firstIssue
		e.lastAction = joinActions(actions)
		e.lastHealAt = now
		e.healthySince = time.Time{}

		if int(e.attempts) >= e.cfg.MaxAttempts {
			e.state = pulsev1.HealState_HEAL_STATE_LATCHED_FAULT
			log.Error("LATCHED_FAULT: max_attempts reached",
				"attempts", e.attempts, "request_id", requestID,
				slog.String("component", "audit"),
			)
		} else {
			e.state = pulsev1.HealState_HEAL_STATE_DEGRADED
		}
	} else if allHealthy {
		if e.healthySince.IsZero() {
			e.healthySince = now
		}
		if now.Sub(e.healthySince) >= e.cfg.HealthyResetAfter.D() {
			e.attempts = 0
		}
		e.state = pulsev1.HealState_HEAL_STATE_HEALTHY
		e.hardwareFault = false
		if firstIssue == "" {
			e.lastIssue = ""
		}
	}

	proto := e.buildProto()
	e.holder.set(proto)

	return HealResult{
		Status:       proto,
		ActionsTaken: actions,
		Message:      firstIssue,
	}
}

func (e *Engine) publishStatus() {
	e.mu.Lock()
	proto := e.buildProto()
	e.mu.Unlock()
	e.holder.set(proto)
}

func (e *Engine) buildProto() *pulsev1.HealthCheckStatus {
	var lastHealMs int64
	if !e.lastHealAt.IsZero() {
		lastHealMs = e.lastHealAt.UnixMilli()
	}
	return &pulsev1.HealthCheckStatus{
		State:          e.state,
		Attempts:       e.attempts,
		MaxAttempts:    uint32(e.cfg.MaxAttempts),
		LastIssue:      e.lastIssue,
		LastAction:     e.lastAction,
		LastHealUnixMs: lastHealMs,
		HardwareFault:  e.hardwareFault,
	}
}

func joinActions(actions []string) string {
	if len(actions) == 0 {
		return ""
	}
	out := actions[0]
	for _, a := range actions[1:] {
		out += "; " + a
	}
	return out
}
