package api

import (
	"context"
	"net/http"
	"slices"

	"harness/internal/orchestrator"
	"harness/internal/store"
)

// pipeline avvia una catena: ogni passo riceve la risposta del precedente. Tutti
// i passi passano dagli stessi controlli di una richiesta prima che il primo
// consumi quota, e nulla resta in memoria se uno fallisce.
func (s *Server) pipeline(w http.ResponseWriter, r *http.Request, p principal) (startReply, error) {
	var body struct {
		Project     string `json:"project"`
		MemoryLevel string `json:"memory_level"`
		AllowCloud  bool   `json:"allow_cloud"`
		// CloudEngines sono i motori confermati, uno per ogni domanda di consenso.
		CloudEngines []string `json:"cloud_engines"`
		Steps        []struct {
			Prompt     string   `json:"prompt"`
			Purpose    string   `json:"purpose"`
			OutputType string   `json:"output_type"`
			Engine     string   `json:"engine"`
			FileIDs    []string `json:"file_ids"`
			UseContext bool     `json:"use_context"`
			Skills     []string `json:"skills"`
		} `json:"steps"`
	}
	if err := decode(w, r, true, &body); err != nil {
		return nil, err
	}
	if n := len(body.Steps); n < store.MinSteps || n > store.MaxSteps {
		return nil, invalid("Una catena ha da 2 a 6 passi.")
	}
	for i := range body.CloudEngines {
		if err := s.known(&body.CloudEngines[i]); err != nil {
			return nil, err
		}
	}
	out := orchestrator.Pipeline{}
	var seen orchestrator.Carry
	for _, x := range body.Steps {
		req := orchestrator.Request{Project: body.Project, MemoryLevel: body.MemoryLevel, AllowCloud: body.AllowCloud, Prompt: x.Prompt, Purpose: x.Purpose, OutputType: x.OutputType, Engine: x.Engine, FileIDs: x.FileIDs, UseContext: x.UseContext, Skills: x.Skills}
		// Il motore si fissa qui: il consenso vale per quello mostrato.
		// Un passo eredita i vincoli dei dati letti dai precedenti.
		plan, err := s.admit(p, "", &req, seen)
		if plan.Engine.ID != "" && slices.Contains(body.CloudEngines, plan.Engine.ID) {
			req.CloudEngine = plan.Engine.ID
			plan, err = s.admit(p, "", &req, seen)
		}
		if err != nil {
			return nil, err
		}
		seen = plan.Carry
		if req.Engine == "" {
			req.AutoSelected = true
			req.Engine, req.Reason = plan.Engine.ID, plan.Reason
		}
		out.Steps = append(out.Steps, req)
	}
	id := s.launch(p, func(ctx context.Context, emit orchestrator.Emit) error {
		_, err := s.runner.Pipeline(ctx, out, emit)
		return err
	})
	return startReply{"run_id": id}, nil
}
