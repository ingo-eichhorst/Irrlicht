package main

import (
	"fmt"
	"net/http"
	"time"

	accessdoor "irrlicht/core/adapters/inbound/access"
	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/access"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// newAccessRecorder builds the recorder of what tool calls touched (#2375). It
// keeps nothing until connectAccess has told it where to ask for the user's
// permission.
func newAccessRecorder(home string, all []agent.Agent, logger outbound.Logger) *services.AccessRecorder {
	return services.NewAccessRecorder(filesystem.NewAccessStore(dataDir(home)), agents.AccessReaders(all), logger, time.Now)
}

// accessAnswers joins the recorder with what the daemon knows of sessions it has
// no record of.
type accessAnswers struct {
	*services.AccessRecorder
	sessions outbound.SessionRepository
}

func (a accessAnswers) Answer(ids []string, names bool) (access.Document, bool) {
	return a.Document(ids, names, func(id string) *session.SessionState {
		s, _ := a.sessions.Load(id)
		return s
	})
}

// connectAccess gives recorder the user's two permissions and serves the record to
// programs on this machine. Call it before the detector runs, or the first pass
// over the transcripts is not recorded.
func connectAccess(mux *http.ServeMux, recorder *services.AccessRecorder, permService *services.PermissionService, sessions outbound.SessionRepository, numbersOnly *services.NumbersOnlyGate, logger outbound.Logger) {
	granted := func(key string) func() bool {
		return func() bool { return permService.Granted(accessdoor.Name, key) }
	}
	recorder.SetGrants(granted(accessdoor.PermissionKeyCounts), granted(accessdoor.PermissionKeyNames))
	err := recorder.Settle(func(sessionID, folder string) bool {
		s, _ := sessions.Load(sessionID)
		return s != nil && s.NumbersOnly != "" || numbersOnly.CoversDir(folder)
	})
	if err != nil {
		logger.LogError("access", "", fmt.Sprintf("the stored record was not brought in line with the permissions and the numbers-only folders: %v", err))
	}
	answers := accessAnswers{recorder, sessions}
	mux.HandleFunc("GET /api/v1/access", localhostOnly(accessdoor.NewGetHandler(answers)))
	mux.HandleFunc("DELETE /api/v1/access", localhostOnly(accessdoor.NewDeleteHandler(answers, logger)))
}
