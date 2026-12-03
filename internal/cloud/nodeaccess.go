package cloud

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	cfntypes "github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// nodeTagKey is the tag the deploy Lambda puts on each node's own resources,
// its value the node's name (ENV_TAG_KEY in remote/lambda/shared/environments.ts).
const nodeTagKey = "cloud-vm-llm:env"

// daemonAPIPort is the port the on-instance daemon serves its control API on
// (DAEMON_API_PORT in remote/lambda/shared/environments.ts). The control
// plane's security group is admitted on it by each node's own group.
const daemonAPIPort = 4242

// controlPlaneSGLogicalPrefix is the start of the control-plane security
// group's logical id in the stack (`ControlPlaneSg` in remote/lib/llm-stack.ts;
// CDK appends a hash).
const controlPlaneSGLogicalPrefix = "ControlPlaneSg"

// NodeIngress is one cloud node's security group as EC2 reports it. The deploy
// Lambda creates these groups outside the control-plane stack, so they outlive
// a stack that is torn down and created again, still admitting the security
// group the old stack had.
type NodeIngress struct {
	Node    string
	GroupID string
	// DaemonSources are the security groups admitted on the daemon port.
	DaemonSources []string
}

// AdmitsDaemonFrom reports whether the group admits sg on the daemon port.
func (n NodeIngress) AdmitsDaemonFrom(sg string) bool {
	return slices.Contains(n.DaemonSources, sg)
}

// NodeIngresses lists every cloud node's security group in the account and
// region, sorted by node name. It reads EC2 directly rather than the control
// plane, so it works while no control plane is deployed.
func NodeIngresses(ctx context.Context, cfg aws.Config) ([]NodeIngress, error) {
	p := ec2.NewDescribeSecurityGroupsPaginator(ec2.NewFromConfig(cfg), &ec2.DescribeSecurityGroupsInput{
		Filters: []ec2types.Filter{{Name: aws.String("tag-key"), Values: []string{nodeTagKey}}},
	})
	var groups []ec2types.SecurityGroup
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing cloud nodes' security groups: %w", err)
		}
		groups = append(groups, page.SecurityGroups...)
	}
	return nodeIngressFrom(groups), nil
}

// nodeIngressFrom maps EC2 security groups onto NodeIngress values. A group
// without a node tag value is skipped.
func nodeIngressFrom(groups []ec2types.SecurityGroup) []NodeIngress {
	var out []NodeIngress
	for _, g := range groups {
		n := NodeIngress{GroupID: aws.ToString(g.GroupId)}
		for _, t := range g.Tags {
			if aws.ToString(t.Key) == nodeTagKey {
				n.Node = aws.ToString(t.Value)
			}
		}
		if n.Node == "" {
			continue
		}
		for _, p := range g.IpPermissions {
			if !coversPort(p, daemonAPIPort) {
				continue
			}
			for _, pair := range p.UserIdGroupPairs {
				if id := aws.ToString(pair.GroupId); id != "" && !slices.Contains(n.DaemonSources, id) {
					n.DaemonSources = append(n.DaemonSources, id)
				}
			}
		}
		out = append(out, n)
	}
	slices.SortFunc(out, func(a, b NodeIngress) int { return strings.Compare(a.Node, b.Node) })
	return out
}

// coversPort reports whether an ingress rule admits TCP traffic on port.
func coversPort(p ec2types.IpPermission, port int32) bool {
	if aws.ToString(p.IpProtocol) == "-1" {
		return true
	}
	if aws.ToString(p.IpProtocol) != "tcp" || p.FromPort == nil || p.ToPort == nil {
		return false
	}
	return *p.FromPort <= port && port <= *p.ToPort
}

// ControlPlaneSecurityGroup returns the id of the security group the named
// control-plane stack currently holds for its Lambdas. It returns "" with no
// error when the stack has no such group.
func ControlPlaneSecurityGroup(ctx context.Context, cfg aws.Config, stackName string) (string, error) {
	p := cloudformation.NewListStackResourcesPaginator(cloudformation.NewFromConfig(cfg), &cloudformation.ListStackResourcesInput{
		StackName: aws.String(stackName),
	})
	var resources []cfntypes.StackResourceSummary
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return "", fmt.Errorf("listing stack %q resources: %w", stackName, err)
		}
		resources = append(resources, page.StackResourceSummaries...)
	}
	return controlPlaneSGFrom(resources), nil
}

// controlPlaneSGFrom picks the control-plane security group's physical id out
// of a stack's resources, or "" when there is none.
func controlPlaneSGFrom(resources []cfntypes.StackResourceSummary) string {
	for _, r := range resources {
		if aws.ToString(r.ResourceType) == "AWS::EC2::SecurityGroup" &&
			strings.HasPrefix(aws.ToString(r.LogicalResourceId), controlPlaneSGLogicalPrefix) {
			return aws.ToString(r.PhysicalResourceId)
		}
	}
	return ""
}
