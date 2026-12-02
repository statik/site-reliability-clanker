package setup

import (
	"context"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// foundRouter is an ECS service that runs the Tailscale image as a subnet router.
type foundRouter struct {
	Service string
	Subnets []string
	Groups  []string
	Routes  []string
}

type ecsService struct {
	Name    string
	Task    string
	Running int32
	Subnets []string
	Groups  []string
}

// describeLimit is the number of services that one describe call of ECS takes.
const describeLimit = 10

// serviceARNs lists the services of one cluster.
func (a AWS) serviceARNs(ctx context.Context, client *ecs.Client, cluster string) ([]string,
	error) {
	arns := []string{}
	pages := ecs.NewListServicesPaginator(client, &ecs.ListServicesInput{
		Cluster: aws.String(cluster)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		arns = append(arns, page.ServiceArns...)
	}
	return arns, nil
}

// serviceOf returns what the survey reads of a service: its task, its running tasks, and the
// subnets and security groups of its network.
func serviceOf(service ecstypes.Service) ecsService {
	found := ecsService{Name: aws.ToString(service.ServiceName),
		Task: aws.ToString(service.TaskDefinition), Running: service.RunningCount}
	if network := service.NetworkConfiguration; network != nil &&
		network.AwsvpcConfiguration != nil {
		found.Subnets = network.AwsvpcConfiguration.Subnets
		found.Groups = network.AwsvpcConfiguration.SecurityGroups
	}
	return found
}

// services returns the running services of one cluster that have subnets of their own.
func (a AWS) services(ctx context.Context, client *ecs.Client, cluster string) ([]ecsService,
	error) {
	arns, err := a.serviceARNs(ctx, client, cluster)
	if err != nil {
		return nil, err
	}
	running := []ecsService{}
	for chunk := range slices.Chunk(arns, describeLimit) {
		described, err := client.DescribeServices(ctx, &ecs.DescribeServicesInput{
			Cluster: aws.String(cluster), Services: chunk})
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, service := range described.Services {
			if found := serviceOf(service); found.Running > 0 && len(found.Subnets) > 0 {
				running = append(running, found)
			}
		}
	}
	return running, nil
}

// advertised returns the routes of the Tailscale container of a task definition, or nil
// when the task has none. The call reads only the image and the TS_ROUTES setting, and
// no secret of the task.
func (a AWS) advertised(ctx context.Context, client *ecs.Client, task string) ([]string,
	error) {
	answer, err := client.DescribeTaskDefinition(ctx, &ecs.DescribeTaskDefinitionInput{
		TaskDefinition: aws.String(task)})
	if err != nil {
		return nil, a.sdkFailure(err)
	}
	if answer.TaskDefinition == nil {
		return nil, nil
	}
	for _, container := range answer.TaskDefinition.ContainerDefinitions {
		routes := tailscaleRoutes(container)
		if strings.Contains(aws.ToString(container.Image), "tailscale") && routes != "" {
			return splitRoutes(routes), nil
		}
	}
	return nil, nil
}

// splitRoutes returns the routes of a TS_ROUTES setting.
func splitRoutes(routes string) []string {
	split := []string{}
	for _, route := range strings.Split(routes, ",") {
		if route = strings.TrimSpace(route); route != "" {
			split = append(split, route)
		}
	}
	return split
}

// tailscaleRoutes returns the first TS_ROUTES setting of a container, or "".
func tailscaleRoutes(container ecstypes.ContainerDefinition) string {
	for _, setting := range container.Environment {
		if aws.ToString(setting.Name) == "TS_ROUTES" {
			return aws.ToString(setting.Value)
		}
	}
	return ""
}

// clusterARNs lists the ECS clusters of a region.
func (a AWS) clusterARNs(ctx context.Context, client *ecs.Client) ([]string, error) {
	clusters := []string{}
	pages := ecs.NewListClustersPaginator(client, &ecs.ListClustersInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		clusters = append(clusters, page.ClusterArns...)
	}
	return clusters, nil
}

// routers finds the Tailscale subnet routers that run as ECS services in a region.
func (a AWS) routers(ctx context.Context, region string) ([]foundRouter, error) {
	client, err := sdkClient(ctx, a, region, newECS)
	if err != nil {
		return nil, err
	}
	clusters, err := a.clusterARNs(ctx, client)
	if err != nil {
		return nil, err
	}
	found := []foundRouter{}
	for _, cluster := range clusters {
		routers, err := a.clusterRouters(ctx, client, cluster)
		if err != nil {
			return nil, err
		}
		found = append(found, routers...)
	}
	return found, nil
}

// clusterRouters finds the Tailscale subnet routers that run as services of one cluster.
func (a AWS) clusterRouters(ctx context.Context, client *ecs.Client, cluster string) (
	[]foundRouter, error) {
	services, err := a.services(ctx, client, cluster)
	if err != nil {
		return nil, err
	}
	found := []foundRouter{}
	for _, service := range services {
		routes, err := a.advertised(ctx, client, service.Task)
		if err != nil {
			return nil, err
		}
		if len(routes) > 0 {
			found = append(found, foundRouter{Service: service.Name, Subnets: service.Subnets,
				Groups: service.Groups, Routes: routes})
		}
	}
	return found, nil
}

// routerOf returns the router that runs in a subnet of the network, or nil.
func routerOf(n Network, routers []foundRouter) *Router {
	own := map[string]bool{}
	for _, subnet := range n.Subnets {
		own[subnet.ID] = true
	}
	for _, router := range routers {
		if !slices.ContainsFunc(router.Subnets, func(id string) bool { return own[id] }) {
			continue
		}
		found := &Router{Service: router.Service, Routes: router.Routes,
			Covers: covers(router.Routes, n.CIDR)}
		if len(router.Groups) > 0 {
			found.SecurityGroup = router.Groups[0]
		}
		return found
	}
	return nil
}

// covers reports whether one of the routes holds the whole address range.
func covers(routes []string, cidr string) bool {
	whole, ok := prefix(cidr)
	if !ok {
		return false
	}
	for _, route := range routes {
		advertised, ok := prefix(route)
		if ok && advertised.Bits() <= whole.Bits() && advertised.Contains(whole.Addr()) {
			return true
		}
	}
	return false
}
