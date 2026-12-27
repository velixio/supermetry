package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/appquery"
)

type vitalsError struct{ err error }

func (v vitalsError) Vitals(context.Context, api.VitalsRequest) (api.VitalsResponse, error) {
	return api.VitalsResponse{}, v.err
}

func TestLinkedVitalsPassTheFirstDayOn(t *testing.T) {
	day := time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC)
	busy := errors.New("busy")
	var early *appquery.VitalsRangeError
	if _, _, _, err := linkedVitals(vitalsError{&api.RawRangeError{AvailableFrom: day}})(t.Context(), 1, appquery.Filter{}); !errors.As(err, &early) || !early.AvailableFrom.Equal(day) {
		t.Errorf("for a range that starts too early: %v", err)
	}
	if _, _, _, err := linkedVitals(vitalsError{busy})(t.Context(), 1, appquery.Filter{}); err != busy {
		t.Errorf("for another error: %v", err)
	}
}
