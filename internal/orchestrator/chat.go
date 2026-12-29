package orchestrator

import (
	"slices"

	"harness/internal/envelope"
)

const maxPreviousTurns = 4

// previousTurns recupera coppie richiesta-risposta dello stesso progetto.
// Un rilancio ha un genitore di provenienza, ma non ne usa la risposta come
// turno precedente: in quel caso la conversazione inizia dal rilancio.
func (o *Runner) previousTurns(r *Request, e envelope.Envelope) error {
	if e.Execution.Engine == "memoria" || (r.Project != "" && r.Project != e.Context.Project) {
		return ErrInput
	}
	r.Project, r.Engine, r.Purpose, r.OutputType = e.Context.Project, e.Execution.Engine, e.Intent.Purpose, "text"
	r.Auto, r.AutoSelected = false, false
	var turns [][2]envelope.FileRef
	for range maxPreviousTurns {
		prompt, answer := chatRef(e.Data.Inputs, "prompt"), chatRef(e.Data.Outputs, "response")
		if prompt.FileID == "" || answer.FileID == "" {
			return ErrInput
		}
		prompt.Role, answer.Role = "context", "previous"
		turns = append(turns, [2]envelope.FileRef{prompt, answer})
		if e.Identity.ParentExchangeID == "" || chatRef(e.Data.Inputs, "previous").FileID == "" || len(turns) == maxPreviousTurns {
			break
		}
		parent, err := o.Store.Exchange(e.Identity.ParentExchangeID)
		if err != nil {
			return err
		}
		if parent.Envelope.Context.Project != r.Project {
			break
		}
		ref := chatRef(parent.Envelope.Data.Outputs, "response")
		ref.Role = "previous"
		if !slices.Contains(e.Data.Inputs, ref) {
			break
		}
		e = parent.Envelope
	}
	r.refs = nil
	for _, turn := range slices.Backward(turns) {
		r.refs = append(r.refs, turn[:]...)
	}
	return nil
}

func chatRef(refs []envelope.FileRef, role string) envelope.FileRef {
	for _, ref := range refs {
		if ref.Role == role {
			return ref
		}
	}
	return envelope.FileRef{}
}
