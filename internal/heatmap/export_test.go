package heatmap

import "time"

// SetNow fixes the clock of the service under test.
func (s *Service) SetNow(now func() time.Time) { s.now = now }
