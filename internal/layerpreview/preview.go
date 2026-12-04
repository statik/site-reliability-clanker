// Package layerpreview lists the resources that the OpenTofu configuration of a layer
// declares, with the resources of the local modules that it calls, and estimates the
// weekly price of each resource whose size the inputs of the environment fix. The core
// shows it for a layer that it plans at apply time, so that an approver sees what such a
// layer creates. It reads the configuration only: it runs no OpenTofu and calls no cloud.
package layerpreview

import (
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"

	"github.com/statik/site-reliability-clanker/internal/permtable"
	"github.com/statik/site-reliability-clanker/internal/price"
)

// Resource is one resource block of the configuration.
type Resource struct {
	// Address is the address of the block, with the module calls that lead to it and
	// without instance keys, such as module.cluster.aws_eks_node_group.default.
	Address string `json:"address"`
	Type    string `json:"type"`
	// Note says how many instances count or for_each makes, or what the number depends on
	// when the inputs do not fix it. It is empty for a block without count and for_each.
	Note string `json:"note,omitempty"`
	// Size is what AWS bills for all instances of the block, such as "2 × t4g.medium". It
	// is empty when the preview has no price for the resource.
	Size string `json:"size,omitempty"`
	// WeeklyUSD is the estimated price of one week of all instances of the block. It is
	// zero when the preview has no price for the resource.
	WeeklyUSD float64 `json:"weekly_usd,omitempty"`
}

// Preview is what the configuration of one layer declares.
type Preview struct {
	Layer     string     `json:"layer"`
	Resources []Resource `json:"resources"`
	// WeeklyUSD is the sum of the prices of the resources. A resource without a price is
	// not in it.
	WeeklyUSD float64 `json:"weekly_usd"`
	// PriceRegion and PricesChecked name the price list of the estimate.
	PriceRegion   string `json:"price_region"`
	PricesChecked string `json:"prices_checked"`
	// Error says why the configuration could not be read. A preview with an error has no
	// resources.
	Error string `json:"error,omitempty"`
	// Rehearsal is what the IAM simulator says about the calls of the apply of the layer,
	// when its resources are created. The core adds it on AWS; the preview itself does not.
	Rehearsal *permtable.Rehearsal `json:"rehearsal,omitempty"`
}

// maxDepth bounds a chain of module calls. OpenTofu refuses a module that calls itself,
// and the bound stops the preview of such a module.
const maxDepth = 16

// Layer reads the configuration in the directory dir of files and lists its resources.
// The source of a local module is a path from dir, so files must hold the modules too.
// inputs are the variables of a job of the layer, as TF_VAR_<name> to the text of the
// value. The terraform.tfvars file in dir wins over them, as it does for OpenTofu.
func Layer(files fs.FS, dir string, inputs map[string]string) (Preview, error) {
	root, err := readModule(files, dir)
	if err != nil {
		return Preview{}, err
	}
	values, err := rootValues(files, root, inputs)
	if err != nil {
		return Preview{}, err
	}
	w := walker{files: files, resources: []Resource{}}
	if err := w.walk(root, values, scope{count: one}); err != nil {
		return Preview{}, err
	}
	preview := Preview{Layer: path.Base(dir), Resources: w.resources,
		PriceRegion: price.AWS.Region, PricesChecked: price.AWS.Checked}
	for _, resource := range preview.Resources {
		preview.WeeklyUSD += resource.WeeklyUSD
	}
	return preview, nil
}

// instances is the number of instances of a block, or why the preview does not know it.
type instances struct {
	n     int
	known bool
	note  string
}

// one is a block without count and for_each.
var one = instances{n: 1, known: true}

// times returns the instances of a block inside a module call with the instances outer.
func (outer instances) times(inner instances) instances {
	notes := []string{}
	for _, note := range []string{outer.note, inner.note} {
		if note != "" {
			notes = append(notes, note)
		}
	}
	return instances{n: outer.n * inner.n, known: outer.known && inner.known,
		note: strings.Join(notes, "; ")}
}

// scope is the place of a module in the layer: the address of its call, the instances of
// the calls that lead to it, and the number of those calls.
type scope struct {
	prefix string
	count  instances
	depth  int
}

// walker collects the resources of a module and of the local modules that it calls.
type walker struct {
	files     fs.FS
	resources []Resource
}

func (w *walker) walk(mod module, vars map[string]cty.Value, at scope) error {
	for _, block := range mod.blocks {
		var err error
		if block.Type == "module" {
			err = w.call(mod, block, vars, at)
		} else {
			err = w.resource(mod, block, vars, at)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (w *walker) resource(mod module, block *hclsyntax.Block, vars map[string]cty.Value,
	at scope) error {
	if len(block.Labels) != 2 {
		return fmt.Errorf("%s: a resource block needs a type and a name", block.DefRange())
	}
	kind := block.Labels[0]
	count := at.count.times(mod.instances(block, vars))
	resource := Resource{Address: at.prefix + kind + "." + block.Labels[1], Type: kind,
		Note: count.note}
	if count.known && count.n > 0 {
		resource.Size, resource.WeeklyUSD = priceOf(kind, block.Body, vars, count.n)
	}
	w.resources = append(w.resources, resource)
	return nil
}

// call lists the resources of a module call. A module from outside the repository is one
// entry without resources.
func (w *walker) call(mod module, block *hclsyntax.Block, vars map[string]cty.Value,
	at scope) error {
	if len(block.Labels) != 1 {
		return fmt.Errorf("%s: a module block needs a name", block.DefRange())
	}
	address := at.prefix + "module." + block.Labels[0]
	source, err := mod.source(block)
	if err != nil {
		return fmt.Errorf("%s: %w", address, err)
	}
	if !strings.HasPrefix(source, "./") && !strings.HasPrefix(source, "../") {
		w.resources = append(w.resources, Resource{Address: address, Type: "module",
			Note: "Its source " + source + " is outside the repository, so its resources " +
				"are not listed"})
		return nil
	}
	if at.depth >= maxDepth {
		return fmt.Errorf("%s: more than %d nested module calls", address, maxDepth)
	}
	child, err := readModule(w.files, path.Join(mod.dir, source))
	if err != nil {
		return fmt.Errorf("%s: %w", address, err)
	}
	count := mod.instances(block, vars)
	if count.note != "" {
		count.note = address + ": " + count.note
	}
	inner := scope{prefix: address + ".", count: at.count.times(count), depth: at.depth + 1}
	return w.walk(child, child.arguments(block, vars), inner)
}
