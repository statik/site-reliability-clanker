package awstest

import (
	"encoding/xml"
	"net/http"
	"regexp"
)

// LoadBalancer is a load balancer of Elastic Load Balancing.
type LoadBalancer struct {
	Region string
	Name   string
	// Type is application, network or gateway.
	Type string
	ARN  string
	VPC  string
	Tags map[string]string
}

// EKSEndpoint is an EKS cluster with its API server.
type EKSEndpoint struct {
	Name string
	// Endpoint is the URL of the API server.
	Endpoint string
	VPC      string
	// Public says that the API server has a public endpoint as well as the private one.
	Public bool
}

var eksRoutes = []route{
	{method: http.MethodGet, path: regexp.MustCompile(`^/clusters$`), service: "eks",
		operation: "ListClusters"},
	{method: http.MethodGet, path: regexp.MustCompile(`^/clusters/(?P<name>[^/]+)$`),
		service: "eks", operation: "DescribeCluster"},
}

func (a *Account) describeEKSCluster(req *request) (any, error) {
	name := req.Params.Get("name")
	for _, cluster := range a.EKSEndpoints {
		if cluster.Name == name {
			return map[string]any{"cluster": map[string]any{"name": name,
				"endpoint": cluster.Endpoint, "status": "ACTIVE",
				"resourcesVpcConfig": map[string]any{"vpcId": cluster.VPC,
					"endpointPublicAccess": cluster.Public, "endpointPrivateAccess": true}}}, nil
		}
	}
	return nil, &Error{Status: http.StatusNotFound, Code: "ResourceNotFoundException",
		Message: "No cluster found for name: " + name + "."}
}

func init() {
	register("ssm", map[string]handler{"GetParameter": (*Account).getParameter})
	register("servicequotas", map[string]handler{
		"GetServiceQuota":           (*Account).getServiceQuota,
		"GetAWSDefaultServiceQuota": (*Account).getDefaultServiceQuota,
	})
	register("elasticloadbalancing", map[string]handler{
		"DescribeLoadBalancers": (*Account).describeLoadBalancers,
		"DescribeTargetGroups":  (*Account).describeTargetGroups,
		"DescribeTags":          (*Account).describeBalancerTags,
	})
	register("eks", map[string]handler{"ListClusters": (*Account).listEKSClusters,
		"DescribeCluster": (*Account).describeEKSCluster})
	register("monitoring", map[string]handler{
		"GetMetricStatistics": (*Account).getMetricStatistics,
	})
}

func (a *Account) getParameter(req *request) (any, error) {
	name := req.str("Name")
	value, found := a.Parameters[name]
	if !found {
		return nil, &Error{Code: "ParameterNotFound", Message: "parameter " + name +
			" not found"}
	}
	return map[string]any{"Parameter": map[string]any{"Name": name, "Value": value,
		"Type": "String"}}, nil
}

// quota answers a quota of a table, or refuses a code without a value there.
func quota(values map[string]float64, req *request) (any, error) {
	code := req.str("QuotaCode")
	value, found := values[code]
	if !found {
		return nil, &Error{Code: "NoSuchResourceException",
			Message: "The request failed because the specified quota " + code +
				" does not exist."}
	}
	return map[string]any{"Quota": map[string]any{"QuotaCode": code,
		"ServiceCode": req.str("ServiceCode"), "Value": value}}, nil
}

func (a *Account) getServiceQuota(req *request) (any, error) {
	return quota(a.Quotas, req)
}

func (a *Account) getDefaultServiceQuota(req *request) (any, error) {
	return quota(a.DefaultQuotas, req)
}

func (a *Account) describeLoadBalancers(req *request) (any, error) {
	type balancer struct {
		Name string `xml:"LoadBalancerName"`
		Type string `xml:"Type"`
		ARN  string `xml:"LoadBalancerArn,omitempty"`
		VPC  string `xml:"VpcId,omitempty"`
	}
	found := []balancer{}
	for _, one := range a.LoadBalancers {
		if inRegion(one.Region, req.Region) {
			found = append(found, balancer{Name: one.Name, Type: one.Type, ARN: one.ARN,
				VPC: one.VPC})
		}
	}
	items, next, err := page(found, req.Params.Get("Marker"), a.pageSize())
	return struct {
		XMLName   xml.Name   `xml:"DescribeLoadBalancersResponse"`
		Balancers []balancer `xml:"DescribeLoadBalancersResult>LoadBalancers>member"`
		Next      string     `xml:"DescribeLoadBalancersResult>NextMarker,omitempty"`
	}{Balancers: items, Next: next}, err
}

func (a *Account) listEKSClusters(req *request) (any, error) {
	items, next, err := page(a.EKSClusters, req.Params.Get("nextToken"), a.pageSize())
	answer := map[string]any{"clusters": items}
	if next != "" {
		answer["nextToken"] = next
	}
	return answer, err
}

// getMetricStatistics answers the maximums of a metric, one data point each.
func (a *Account) getMetricStatistics(req *request) (any, error) {
	name := req.str("MetricName")
	points := []any{}
	for _, maximum := range a.Maximums[name] {
		points = append(points, map[string]any{"Maximum": maximum})
	}
	return map[string]any{"Label": name, "Datapoints": points}, nil
}
