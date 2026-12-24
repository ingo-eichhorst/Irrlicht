package services_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/config"
	"irrlicht/core/domain/permission"
)

// answerLines returns the logged lines that record an answer.
func answerLines(log *mockLogger) []string {
	var out []string
	for _, line := range log.infoSnapshot() {
		if strings.Contains(line, ": answered ") {
			out = append(out, line)
		}
	}
	return out
}

// TestPermissionAnswerIsLogged: every answer that changes a permission leaves
// its own line, also when the permission has no closure ("transcripts") and so
// no effect line.
func TestPermissionAnswerIsLogged(t *testing.T) {
	log := &mockLogger{}
	svc := services.NewPermissionService(services.PermissionServiceDeps{
		Agents:    []agent.Agent{testAgentDecl(&effectCounter{})},
		Store:     &mockPermStore{},
		Push:      &mockPush{},
		Log:       log,
		Mode:      config.PermissionModeAsk,
		Registrar: &mockRegistrar{},
	})
	svc.Start(context.Background())

	answer := func(perm string, grant bool) {
		t.Helper()
		if err := svc.Answer([]services.PermissionAnswer{{Agent: "testagent", Permission: perm, Grant: grant}}); err != nil {
			t.Fatalf("Answer(%s, %v): %v", perm, grant, err)
		}
	}
	answer("transcripts", true)
	answer("transcripts", true) // the other surface's duplicate changes nothing
	answer("transcripts", false)
	answer("config", false)

	want := []string{
		"testagent/transcripts: answered granted (was pending)",
		"testagent/transcripts: answered denied (was granted)",
		"testagent/config: answered denied (was pending)",
	}
	if got := answerLines(log); !slices.Equal(got, want) {
		t.Errorf("answer lines =\n  %q\nwant\n  %q", got, want)
	}

	if err := svc.Answer([]services.PermissionAnswer{{Agent: "testagent", Permission: "nope", Grant: true}}); err == nil {
		t.Fatal("an unknown permission was accepted")
	}
	if got := answerLines(log); len(got) != len(want) {
		t.Errorf("a refused answer was logged as given: %q", got[len(want):])
	}
}

// TestPermissionAnswerRetryIsLoggedAsRetry: repeating a grant whose effect
// failed runs it again without changing the state, and the line says so.
func TestPermissionAnswerRetryIsLoggedAsRetry(t *testing.T) {
	log := &mockLogger{}
	svc := services.NewPermissionService(services.PermissionServiceDeps{
		Agents: []agent.Agent{{
			Identity: agent.Identity{Name: "testagent"},
			Permissions: []agent.Permission{{
				Key: "config", Kind: permission.KindModify,
				Apply:  func() error { return errors.New("disk full") },
				Remove: func() error { return nil },
			}},
		}},
		Store: &mockPermStore{},
		Push:  &mockPush{},
		Log:   log,
		Mode:  config.PermissionModeAsk,
	})
	grant := []services.PermissionAnswer{{Agent: "testagent", Permission: "config", Grant: true}}
	for range 2 {
		if err := svc.Answer(grant); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"testagent/config: answered granted (was pending)",
		"testagent/config: answered granted again, retrying its failed effect",
	}
	if got := answerLines(log); !slices.Equal(got, want) {
		t.Errorf("answer lines =\n  %q\nwant\n  %q", got, want)
	}
}
