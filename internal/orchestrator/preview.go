package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"path"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/layerpreview"
)

// previewLayers stores a preview of each layer of the work item that is planned at apply
// time, from the configuration at the commit of the work item, in place of the previews
// of an earlier plan. A preview on AWS also has the rehearsal of the permissions of its
// creates (rehearsePreview). A configuration that cannot be read gives a preview with the
// error, and the audit log records it. The plan goes on: the layer is planned at apply
// time, and the policy holds that plan to the create-only envelope.
func (o *Orchestrator) previewLayers(ctx context.Context, wi WorkItem, layers []string) error {
	if _, err := o.DB.Exec(`DELETE FROM layer_previews WHERE work_item = $1`,
		wi.ID); err != nil {
		return fmt.Errorf("remove the previews of %s: %w", wi.ID, err)
	}
	if len(layers) == 0 {
		return nil
	}
	env := o.Envs[wi.Env]
	files, filesErr := o.Forge.Files(PlatformRepo, wi.Commit, "platform")
	for _, layer := range layers {
		preview, err := layerpreview.Preview{}, filesErr
		variables, inputsErr := o.layerInputs(env)
		if err == nil {
			err = inputsErr
		}
		if err == nil {
			preview, err = layerpreview.Layer(files, path.Join("platform/stacks", env.Cloud,
				layer), variables)
		}
		if err != nil {
			preview = layerpreview.Preview{Layer: layer, Resources: []layerpreview.Resource{},
				Error: err.Error()}
			o.emit(audit.Event{Type: "preview.failed", Actor: "orchestrator", Env: wi.Env,
				Layer: layer, WorkItem: wi.ID, Summary: "No preview of " + layer + ": " +
					err.Error()})
		}
		preview.Rehearsal = o.rehearsePreview(ctx, wi, preview)
		text, _ := json.Marshal(preview)
		if _, err := o.DB.Exec(`INSERT INTO layer_previews (work_item, layer, preview)
			VALUES ($1, $2, $3)`, wi.ID, layer, string(text)); err != nil {
			return fmt.Errorf("record the preview of %s %s: %w", wi.ID, layer, err)
		}
	}
	return nil
}

// Previews returns the previews of the layers of a work item that its last plan left for
// apply time, in the order of the layers.
func (o *Orchestrator) Previews(workItem string) ([]layerpreview.Preview, error) {
	rows, err := o.DB.Query(`SELECT preview FROM layer_previews WHERE work_item = $1
		ORDER BY layer`, workItem)
	if err != nil {
		return nil, fmt.Errorf("list the previews of %s: %w", workItem, err)
	}
	defer rows.Close()
	previews := []layerpreview.Preview{}
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return nil, fmt.Errorf("scan a preview of %s: %w", workItem, err)
		}
		var preview layerpreview.Preview
		if err := json.Unmarshal([]byte(text), &preview); err != nil {
			return nil, fmt.Errorf("decode a preview of %s: %w", workItem, err)
		}
		previews = append(previews, preview)
	}
	return previews, rows.Err()
}
