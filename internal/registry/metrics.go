package registry

import (
	"maps"
	"slices"
	"time"

	"harness/internal/store"
)

type Exhausted struct {
	Engine  string    `json:"engine"`
	ResetAt time.Time `json:"reset_at"`
	Source  string    `json:"state_source"`
}

// MetricsReport unisce le misure allo stato di adesso.
type MetricsReport struct {
	Days      int                    `json:"days"`
	Engines   []*store.EngineMetrics `json:"engines"`
	Jobs      store.JobLoad          `json:"jobs"`
	Exhausted []Exhausted            `json:"exhausted"`
}

func Metrics(s *store.Store, c Catalog, projects []string, days int) (r MetricsReport, err error) {
	r.Days, r.Exhausted = days, []Exhausted{}
	if r.Engines, err = s.Metrics(projects, days); err != nil {
		return
	}
	if r.Jobs, err = s.JobLoad(projects); err != nil {
		return
	}
	for _, id := range slices.Sorted(maps.Keys(c)) {
		state, err := s.EngineStatus(id, c[id].Limits, c[id].Cost)
		if err != nil {
			return r, err
		}
		if state.State == "exhausted" {
			r.Exhausted = append(r.Exhausted, Exhausted{id, state.ResetAt, state.Source})
		}
	}
	return
}
