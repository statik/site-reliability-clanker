package awstest

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// Service is a service of an ECS cluster.
type Service struct {
	Region string
	// Cluster is the ARN of the cluster of the service.
	Cluster string
	Name    string
	// TaskDefinition is the ARN of the task definition of the service.
	TaskDefinition string
	Running        int
	Subnets        []string
	Groups         []string
	// Status is ACTIVE when it is empty.
	Status string
}

// TaskDefinition is a revision of an ECS task definition.
type TaskDefinition struct {
	ARN string
	// Status is ACTIVE when it is empty.
	Status     string
	Containers []Container
}

// Container is a container of a task definition.
type Container struct {
	Image       string
	Environment map[string]string
}

func init() {
	register("ecs", map[string]handler{
		"ListClusters":           (*Account).listClusters,
		"ListServices":           (*Account).listServices,
		"DescribeServices":       (*Account).describeServices,
		"DescribeTaskDefinition": (*Account).describeTaskDefinition,
	})
}

// nameOf returns the last part of an ARN, or the name that a call gave.
func nameOf(arnOrName string) string { return arnOrName[strings.LastIndex(arnOrName, "/")+1:] }

// clusters returns the ARNs of the clusters of a region.
func (a *Account) clusters(region string) []string {
	arns := []string{}
	for _, arn := range a.Clusters {
		if strings.Contains(arn, ":"+region+":") && !slices.Contains(arns, arn) {
			arns = append(arns, arn)
		}
	}
	for _, service := range a.Services {
		if inRegion(service.Region, region) && !slices.Contains(arns, service.Cluster) {
			arns = append(arns, service.Cluster)
		}
	}
	return arns
}

func (a *Account) listClusters(req *request) (any, error) {
	items, next, err := page(a.clusters(req.Region), req.str("nextToken"), a.pageSize())
	return map[string]any{"clusterArns": items, "nextToken": optional(next)}, err
}

// serviceARN returns the ARN of a service.
func (a *Account) serviceARN(region string, service Service) string {
	return fmt.Sprintf("arn:aws:ecs:%s:%s:service/%s/%s", region, a.accountID(),
		nameOf(service.Cluster), service.Name)
}

// servicesOf returns the services of a cluster that a call names by name or ARN.
func (a *Account) servicesOf(region, cluster string) []Service {
	found := []Service{}
	for _, service := range a.Services {
		if inRegion(service.Region, region) && nameOf(service.Cluster) == nameOf(cluster) {
			found = append(found, service)
		}
	}
	return found
}

func (a *Account) listServices(req *request) (any, error) {
	arns := []string{}
	for _, service := range a.servicesOf(req.Region, req.str("cluster")) {
		arns = append(arns, a.serviceARN(req.Region, service))
	}
	items, next, err := page(arns, req.str("nextToken"), a.pageSize())
	return map[string]any{"serviceArns": items, "nextToken": optional(next)}, err
}

func (a *Account) describeServices(req *request) (any, error) {
	names := req.strs("services")
	if len(names) > 10 {
		return nil, &Error{Code: "InvalidParameterException",
			Message: "a call describes 10 services or fewer"}
	}
	described := []map[string]any{}
	for _, service := range a.servicesOf(req.Region, req.str("cluster")) {
		arn := a.serviceARN(req.Region, service)
		if !slices.Contains(names, arn) && !slices.Contains(names, service.Name) {
			continue
		}
		described = append(described, map[string]any{"serviceName": service.Name,
			"serviceArn": arn, "taskDefinition": service.TaskDefinition,
			"runningCount": service.Running, "status": cmp.Or(service.Status, "ACTIVE"),
			"networkConfiguration": map[string]any{"awsvpcConfiguration": map[string]any{
				"subnets": service.Subnets, "securityGroups": service.Groups}}})
	}
	return map[string]any{"services": described, "failures": []any{}}, nil
}

func (a *Account) describeTaskDefinition(req *request) (any, error) {
	name := req.str("taskDefinition")
	for _, definition := range a.TaskDefinitions {
		if definition.ARN != name && nameOf(definition.ARN) != name {
			continue
		}
		containers := []map[string]any{}
		for _, container := range definition.Containers {
			environment := []map[string]string{}
			for _, key := range sortedKeys(container.Environment) {
				environment = append(environment, map[string]string{"name": key,
					"value": container.Environment[key]})
			}
			containers = append(containers, map[string]any{"image": container.Image,
				"environment": environment})
		}
		return map[string]any{"taskDefinition": map[string]any{
			"taskDefinitionArn": definition.ARN, "containerDefinitions": containers,
			"status": cmp.Or(definition.Status, "ACTIVE")}}, nil
	}
	return nil, &Error{Code: "ClientException", Message: "Unable to describe task definition."}
}

// optional returns nil for an empty string, so that JSON gives null.
func optional(text string) any {
	if text == "" {
		return nil
	}
	return text
}

func sortedKeys(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
