package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/defos-ai/commander/apps/agents/spawner/runtimes"
)

func (m *Manager) waitReady(ctx context.Context, saved record, uid string, current *observation) (runtimes.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, m.config.RegistrationTimeout)
	defer cancel()
	ticker := time.NewTicker(m.config.PollInterval)
	defer ticker.Stop()
	observed := current.done
	registered := false
	var instance PodState
	for {
		pod, state, err := m.inspect(ctx, saved, uid)
		if err != nil {
			return runtimes.Result{}, err
		}
		if state.Gated {
			return runtimes.Result{}, errors.New("Kubernetes Pod is still gated after activation")
		}
		if err := m.trackInstance(ctx, saved, pod, state, &instance); err != nil {
			return runtimes.Result{}, err
		}
		if !registered {
			select {
			case <-observed:
				if current.err != nil {
					return runtimes.Result{}, current.err
				}
				registered, observed = true, nil
			default:
			}
		}
		if registered && state.Phase == "Running" {
			return m.confirmReady(ctx, saved, uid, pod, instance, current)
		}
		select {
		case <-ctx.Done():
			return runtimes.Result{}, fmt.Errorf("waiting for agent %s registration and running Pod (retry observes this instance): %w", saved.AgentID, ctx.Err())
		case <-observed:
			if current.err != nil {
				return runtimes.Result{}, current.err
			}
			registered, observed = true, nil
		case <-ticker.C:
		}
	}
}

// trackInstance confirms the first running instance and rejects any later
// replacement container.
func (m *Manager) trackInstance(ctx context.Context, saved record, pod Pod, state PodState, instance *PodState) error {
	if state.Phase != "Running" {
		return nil
	}
	if instance.ContainerID == "" {
		if err := m.confirmInstance(ctx, saved, pod, state); err != nil {
			return err
		}
		*instance = state
	} else if !sameInstance(*instance, state) {
		return errors.New("Kubernetes container changed during registration; a replacement requires a new task")
	}
	return nil
}

func (m *Manager) confirmReady(ctx context.Context, saved record, uid string, pod Pod, instance PodState, current *observation) (runtimes.Result, error) {
	// Persistence and registration may take time; verify the same process
	// once more before returning an observed readiness snapshot.
	_, confirmed, err := m.inspect(ctx, saved, uid)
	if err != nil {
		return runtimes.Result{}, err
	}
	if confirmed.Gated || confirmed.Phase != "Running" || !sameInstance(instance, confirmed) {
		return runtimes.Result{}, errors.New("Kubernetes Pod changed or stopped during registration")
	}
	result := cloneRegistrationResult(current.result)
	result.RuntimeDetails = runtimes.KubernetesRuntimeDetails{Namespace: pod.Metadata.Namespace, PodName: pod.Metadata.Name, PodUID: uid}
	return result, nil
}

func sameInstance(a, b PodState) bool {
	return a.ContainerID == b.ContainerID && a.StartedAt == b.StartedAt
}
