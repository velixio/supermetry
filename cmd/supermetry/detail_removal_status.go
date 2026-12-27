package main

import (
	"context"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"supermetry/internal/api"
	"supermetry/internal/detailremoval"
)

// detailRemovalState answers the settings page of a project.
type detailRemovalState struct{ job *detailremoval.Job }

func (s detailRemovalState) DetailRemovalStatus(ctx context.Context, siteID int32) (api.DetailRemovalStatus, error) {
	status, err := s.job.SiteStatus(ctx, siteID)
	if err != nil {
		return api.DetailRemovalStatus{}, err
	}
	date := func(day time.Time) openapi_types.Date { return openapi_types.Date{Time: day} }
	answer := api.DetailRemovalStatus{
		Reasons: []string{}, LastRunAt: status.LastRun, WaitsUntil: status.WaitsUntil, Since: status.Since, NextDeletionAt: status.NextDeletion,
		Kept: []api.DetailRemovalKeptDay{}, KeptTotal: status.KeptTotal, Waiting: []api.DetailRemovalWaitingDay{}, WaitingTotal: status.WaitingTotal,
		CameBack: []api.DetailRemovalReturnedDay{},
		Server:   &api.DetailRemovalServer{OlderConnections: append([]string{}, status.Older...), OlderSeenAt: status.OlderAt},
	}
	answer.Days.Marked, answer.Days.Deleting, answer.Days.Finished = status.Marked, status.Begun, status.Finished
	if status.RecordingDeletionsPending {
		answer.RecordingDeletionsPending = &status.RecordingDeletionsPending
	}
	if status.PausedBy != "" {
		answer.Server.PausedBy = &status.PausedBy
	}
	paused := api.DetailRemovalPausedForProject
	if status.AllPaused {
		paused = api.DetailRemovalPausedForAll
	}
	if status.AllPaused || status.Paused {
		answer.PausedFor = &paused
	}
	for _, reason := range status.Reasons {
		answer.Reasons = append(answer.Reasons, string(reason))
	}
	for _, day := range status.Kept {
		answer.Kept = append(answer.Kept, api.DetailRemovalKeptDay{Day: date(day.Day), Reason: string(day.Reason), LateEvents: day.Late, CanCount: day.CanCount, Accepted: day.Accepted, CountUntil: day.CountUntil})
	}
	for _, day := range status.Waiting {
		answer.Waiting = append(answer.Waiting, api.DetailRemovalWaitingDay{Day: date(day.Day), Since: day.Since, Holds: day.Holds})
	}
	for _, day := range status.CameBack {
		answer.CameBack = append(answer.CameBack, api.DetailRemovalReturnedDay{Day: date(day.Day), At: day.At, Rows: day.Rows})
	}
	return answer, nil
}
