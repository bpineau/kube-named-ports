package gcp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/samber/lo"
	"google.golang.org/api/compute/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

func (g *Groups) syncGroup(ctx context.Context, raw string, ports map[string]int64, refresh func(context.Context) (map[string]int64, error)) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	ref, err := g.instanceGroup(ctx, raw)
	if err != nil {
		return err
	}
	group, err := g.compute.InstanceGroups.Get(ref.project, ref.zone, ref.name).Fields("namedPorts,fingerprint").Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("get instance group: %w", err)
	}
	if _, changed := mergePorts(group.NamedPorts, ports); !changed {
		return nil
	}
	// Discovery and earlier zonal operations can take minutes. A Service may
	// have released a name since then, and subsequent passes cannot undo a write
	// to an unclaimed name. Check the Service cache before submitting an update.
	latest, err := refresh(ctx)
	if err != nil {
		return err
	}
	next, changed := mergePorts(group.NamedPorts, latest)
	if !changed {
		return nil
	}
	log.FromContext(ctx).Info("Updating named ports", "group", ref.name, "zone", ref.zone, "namedPorts", next, "dryRun", g.dryRun)
	if g.dryRun {
		return nil
	}
	if group.Fingerprint == "" {
		return errors.New("instance group returned no fingerprint")
	}
	body := &compute.InstanceGroupsSetNamedPortsRequest{NamedPorts: next, Fingerprint: group.Fingerprint}
	op, err := g.compute.InstanceGroups.SetNamedPorts(ref.project, ref.zone, ref.name, body).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("set named ports: %w", err)
	}
	return g.waitOperation(ctx, ref, op)
}

// Compute permits several port numbers for one name. Only replace entries
// whose name is explicitly declared, retaining every other (name, port) pair.
func mergePorts(current []*compute.NamedPort, desired map[string]int64) ([]*compute.NamedPort, bool) {
	next := make([]*compute.NamedPort, 0, len(current)+len(desired))
	seen := make(map[string]bool, len(desired))
	changed := false
	for _, p := range current {
		port, managed := desired[p.Name]
		if !managed {
			next = append(next, p)
			continue
		}
		if seen[p.Name] || port != p.Port {
			changed = true
		}
		seen[p.Name] = true
	}
	if !changed && len(seen) == len(desired) {
		return current, false
	}
	for name, port := range desired {
		next = append(next, &compute.NamedPort{Name: name, Port: port})
	}
	slices.SortFunc(next, func(a, b *compute.NamedPort) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), cmp.Compare(a.Port, b.Port))
	})
	return next, true
}

func (g *Groups) waitOperation(ctx context.Context, ref groupRef, op *compute.Operation) error {
	name := op.Name
	if op.Status != "DONE" {
		if name == "" {
			return errors.New("received an unnamed Compute operation")
		}
		// wait may return immediately with RUNNING. Space successive long polls.
		err := wait.PollUntilContextCancel(ctx, time.Second, true, func(ctx context.Context) (bool, error) {
			var err error
			op, err = g.compute.ZoneOperations.Wait(ref.project, ref.zone, name).Context(ctx).Do()
			if err != nil {
				return false, err
			}
			return op.Status == "DONE", nil
		})
		if err != nil {
			return fmt.Errorf("wait for operation %s: %w", name, err)
		}
	}
	if op.Error != nil {
		messages := lo.Map(op.Error.Errors, func(e *compute.OperationErrorErrors, _ int) string { return e.Code + ": " + e.Message })
		return fmt.Errorf("operation %s failed: %s", name, strings.Join(messages, ", "))
	}
	if op.HttpErrorStatusCode != 0 {
		return fmt.Errorf("operation %s: HTTP %d: %s", name, op.HttpErrorStatusCode, op.HttpErrorMessage)
	}
	return nil
}
