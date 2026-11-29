package widgets

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mac-lucky/pushward-integrations/shared/pushward"
)

func TestManager_Checks_CreateCarriesSummary(t *testing.T) {
	stub, client, closeSrv := newStubServer(t)
	defer closeSrv()

	var checks []pushward.WidgetCheck
	for i := range 22 {
		checks = append(checks, pushward.WidgetCheck{Label: fmt.Sprintf("node-%02d", i), Severity: pushward.SeveritySuccess})
	}
	checks[1].Severity = pushward.SeverityCritical
	src := ChecksSourceFunc(func(_ context.Context) ([]pushward.WidgetCheck, error) { return checks, nil })

	m, err := New(client, []Spec{{Slug: "nodes", Name: "Nodes", ChecksSource: src, Interval: time.Hour}}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	m.Wait()

	stub.mu.Lock()
	defer stub.mu.Unlock()
	got := stub.gotCreate[0].Content
	if got.Template != pushward.WidgetTemplateStatus {
		t.Errorf("template = %q, want status (defaulted)", got.Template)
	}
	if !slices.Equal(got.Checks, checks[:pushward.MaxWidgetChecks]) {
		t.Errorf("checks = %+v, want the first %d", got.Checks, pushward.MaxWidgetChecks)
	}
	if got.Severity != pushward.SeverityCritical || got.Label != "21 of 22 OK" {
		t.Errorf("severity, label = %q, %q, want critical, \"21 of 22 OK\" over all 22", got.Severity, got.Label)
	}
}

func TestManager_Checks_PatchOnlyOnChange(t *testing.T) {
	stub, client, closeSrv := newStubServer(t)
	defer closeSrv()

	var polls atomic.Int64
	src := ChecksSourceFunc(func(_ context.Context) ([]pushward.WidgetCheck, error) {
		switch n := polls.Add(1); {
		case n <= 3:
			return []pushward.WidgetCheck{{Label: "web", Severity: pushward.SeveritySuccess}}, nil
		case n == 4:
			return nil, ErrNoData // keeps the stored marks
		default:
			return []pushward.WidgetCheck{{Label: "web", Severity: pushward.SeverityWarning}}, nil
		}
	})
	m, err := New(client, []Spec{{Slug: "web", ChecksSource: src, Interval: 10 * time.Millisecond}}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return polls.Load() >= 8 })
	cancel()
	m.Wait()

	stub.mu.Lock()
	defer stub.mu.Unlock()
	if len(stub.gotPatch) != 1 {
		t.Fatalf("patches = %d, want 1 (the change to warning)", len(stub.gotPatch))
	}
	if c := stub.gotPatch[0].Content; c.Severity != pushward.SeverityWarning || c.Label != "0 of 1 OK" {
		t.Errorf("patch severity, label = %q, %q", c.Severity, c.Label)
	}
}

func TestManager_Checks_StatusOnly(t *testing.T) {
	_, client, closeSrv := newStubServer(t)
	defer closeSrv()
	src := ChecksSourceFunc(func(context.Context) ([]pushward.WidgetCheck, error) { return nil, nil })
	if _, err := New(client, []Spec{{Slug: "x", Template: pushward.WidgetTemplateValue, ChecksSource: src}}, quietLogger()); err == nil {
		t.Fatal("New accepted a ChecksSource on the value template")
	}
}
