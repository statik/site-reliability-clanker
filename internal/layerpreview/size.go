package layerpreview

import (
	"fmt"

	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"

	"github.com/statik/site-reliability-clanker/internal/price"
)

// sizer returns the number of billed units of one instance of a resource and the size of
// each unit, and false when the inputs do not fix them.
type sizer func(body *hclsyntax.Body, vars map[string]cty.Value) (int, string, bool)

// sizers are the resource types that the preview can price. Another type has no price.
var sizers = map[string]sizer{
	"aws_eks_cluster":    eksCluster,
	"aws_eks_node_group": nodeGroup,
	"aws_db_instance":    database,
}

// priceOf returns the size of n instances of a resource and their price for one week, or
// nothing when the inputs do not fix the size or the price list has no price for it.
func priceOf(kind string, body *hclsyntax.Body, vars map[string]cty.Value, n int) (string,
	float64) {
	size, ok := sizers[kind]
	if !ok {
		return "", 0
	}
	units, unit, ok := size(body, vars)
	if !ok {
		return "", 0
	}
	hourly, ok := price.AWS.Hourly(unit)
	if !ok {
		return "", 0
	}
	total := n * units
	text := unit
	if total != 1 {
		text = fmt.Sprintf("%d × %s", total, unit)
	}
	return text, hourly * float64(total) * price.HoursEachWeek
}

// eksCluster is the control plane of a cluster with standard support. With extended
// support the price rises when the Kubernetes version leaves standard support, so such a
// cluster has no price.
func eksCluster(body *hclsyntax.Body, vars map[string]cty.Value) (int, string, bool) {
	policy := nestedBlock(body, "upgrade_policy")
	if policy == nil {
		return 0, "", false
	}
	support, ok := stringAttribute(policy, "support_type", vars)
	return 1, price.EKSCluster, ok && support == "STANDARD"
}

// nodeGroup is the nodes of a managed node group with one on-demand instance type and a
// fixed desired size.
func nodeGroup(body *hclsyntax.Body, vars map[string]cty.Value) (int, string, bool) {
	if !onDemand(body, vars) {
		return 0, "", false
	}
	instanceType, ok := onlyString(body, "instance_types", vars)
	if !ok {
		return 0, "", false
	}
	scaling := nestedBlock(body, "scaling_config")
	if scaling == nil {
		return 0, "", false
	}
	attr, ok := scaling.Attributes["desired_size"]
	if !ok {
		return 0, "", false
	}
	value, known := evaluate(attr.Expr, vars)
	if !known {
		return 0, "", false
	}
	desired, ok := wholeNumber(value)
	return desired, instanceType, ok
}

// database is a PostgreSQL instance in one availability zone. Its storage has no price.
func database(body *hclsyntax.Body, vars map[string]cty.Value) (int, string, bool) {
	engine, ok := stringAttribute(body, "engine", vars)
	if !ok || engine != "postgres" || !singleZone(body, vars) {
		return 0, "", false
	}
	class, ok := stringAttribute(body, "instance_class", vars)
	return 1, class, ok
}

// onDemand reports whether a node group runs on-demand instances, which it does without
// capacity_type.
func onDemand(body *hclsyntax.Body, vars map[string]cty.Value) bool {
	if _, given := body.Attributes["capacity_type"]; !given {
		return true
	}
	capacity, ok := stringAttribute(body, "capacity_type", vars)
	return ok && capacity == "ON_DEMAND"
}

// singleZone reports whether a database instance runs in one availability zone, which it
// does without multi_az.
func singleZone(body *hclsyntax.Body, vars map[string]cty.Value) bool {
	attr, given := body.Attributes["multi_az"]
	if !given {
		return true
	}
	value, known := evaluate(attr.Expr, vars)
	if !known {
		return false
	}
	multiAZ, err := convert.Convert(value, cty.Bool)
	return err == nil && !multiAZ.IsNull() && multiAZ.False()
}

// stringAttribute returns the value of an attribute as a string, and false when the
// inputs do not fix it.
func stringAttribute(body *hclsyntax.Body, name string, vars map[string]cty.Value) (string,
	bool) {
	attr, ok := body.Attributes[name]
	if !ok {
		return "", false
	}
	value, known := evaluate(attr.Expr, vars)
	if !known {
		return "", false
	}
	text, err := convert.Convert(value, cty.String)
	if err != nil || text.IsNull() {
		return "", false
	}
	return text.AsString(), true
}

// onlyString returns the one string of a list attribute, and false when the inputs do not
// fix it or the list has another number of strings.
func onlyString(body *hclsyntax.Body, name string, vars map[string]cty.Value) (string, bool) {
	attr, ok := body.Attributes[name]
	if !ok {
		return "", false
	}
	value, known := evaluate(attr.Expr, vars)
	if !known {
		return "", false
	}
	list, err := convert.Convert(value, cty.List(cty.String))
	if err != nil || list.IsNull() || list.LengthInt() != 1 {
		return "", false
	}
	only := list.Index(cty.NumberIntVal(0))
	if only.IsNull() {
		return "", false
	}
	return only.AsString(), true
}

// nestedBlock returns the body of the first nested block of the type, or nil.
func nestedBlock(body *hclsyntax.Body, kind string) *hclsyntax.Body {
	for _, block := range body.Blocks {
		if block.Type == kind {
			return block.Body
		}
	}
	return nil
}
