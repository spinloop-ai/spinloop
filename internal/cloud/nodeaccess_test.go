package cloud

import (
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	cfntypes "github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

func nodeGroup(node, id string, perms ...ec2types.IpPermission) ec2types.SecurityGroup {
	g := ec2types.SecurityGroup{GroupId: aws.String(id), IpPermissions: perms}
	if node != "" {
		g.Tags = []ec2types.Tag{{Key: aws.String(nodeTagKey), Value: aws.String(node)}}
	}
	return g
}

func tcpRule(from, to int32, cidrs []string, groups ...string) ec2types.IpPermission {
	p := ec2types.IpPermission{IpProtocol: aws.String("tcp"), FromPort: aws.Int32(from), ToPort: aws.Int32(to)}
	for _, c := range cidrs {
		p.IpRanges = append(p.IpRanges, ec2types.IpRange{CidrIp: aws.String(c)})
	}
	for _, g := range groups {
		p.UserIdGroupPairs = append(p.UserIdGroupPairs, ec2types.UserIdGroupPair{GroupId: aws.String(g)})
	}
	return p
}

func TestNodeIngressFrom(t *testing.T) {
	groups := []ec2types.SecurityGroup{
		nodeGroup("dev-4", "sg-4",
			tcpRule(8000, 8000, []string{"203.0.113.7/32"}, "sg-gw", "sg-old"),
			tcpRule(4242, 4242, nil, "sg-old")),
		nodeGroup("dev-1", "sg-1",
			tcpRule(8000, 8000, []string{"203.0.113.7/32"}, "sg-gw", "sg-new"),
			tcpRule(4242, 4242, nil, "sg-new")),
		nodeGroup("", "sg-untagged", tcpRule(4242, 4242, nil, "sg-new")),
	}
	got := nodeIngressFrom(groups)
	if len(got) != 2 || got[0].Node != "dev-1" || got[1].Node != "dev-4" {
		t.Fatalf("nodes = %+v, want dev-1 then dev-4 and no untagged group", got)
	}
	if !got[0].AdmitsDaemonFrom("sg-new") || got[0].AdmitsDaemonFrom("sg-old") {
		t.Errorf("dev-1 daemon sources = %v, want only sg-new", got[0].DaemonSources)
	}
	if got[1].AdmitsDaemonFrom("sg-new") {
		t.Errorf("dev-4 admits sg-new on the daemon port: %v", got[1].DaemonSources)
	}
	// The gateway is admitted on the engine port only, never the daemon's.
	if got[0].AdmitsDaemonFrom("sg-gw") {
		t.Errorf("engine-port source counted as a daemon source: %v", got[0].DaemonSources)
	}
	if !slices.Equal(got[1].DaemonSources, []string{"sg-old"}) {
		t.Errorf("dev-4 daemon sources = %v, want [sg-old]", got[1].DaemonSources)
	}
}

func TestCoversPort(t *testing.T) {
	all := ec2types.IpPermission{IpProtocol: aws.String("-1")}
	udp := ec2types.IpPermission{IpProtocol: aws.String("udp"), FromPort: aws.Int32(0), ToPort: aws.Int32(65535)}
	for name, c := range map[string]struct {
		p    ec2types.IpPermission
		want bool
	}{
		"exact":     {tcpRule(4242, 4242, nil), true},
		"range":     {tcpRule(4000, 5000, nil), true},
		"elsewhere": {tcpRule(8000, 8000, nil), false},
		"all":       {all, true},
		"udp":       {udp, false},
	} {
		if got := coversPort(c.p, daemonAPIPort); got != c.want {
			t.Errorf("%s: coversPort = %v, want %v", name, got, c.want)
		}
	}
}

func TestControlPlaneSGFrom(t *testing.T) {
	res := []cfntypes.StackResourceSummary{
		{LogicalResourceId: aws.String("SeedSg50992CB1"), ResourceType: aws.String("AWS::EC2::SecurityGroup"), PhysicalResourceId: aws.String("sg-seed")},
		{LogicalResourceId: aws.String("ControlPlaneSgId1234"), ResourceType: aws.String("AWS::SSM::Parameter"), PhysicalResourceId: aws.String("/param")},
		{LogicalResourceId: aws.String("ControlPlaneSgE7733C9A"), ResourceType: aws.String("AWS::EC2::SecurityGroup"), PhysicalResourceId: aws.String("sg-cp")},
	}
	if got := controlPlaneSGFrom(res); got != "sg-cp" {
		t.Errorf("controlPlaneSGFrom = %q, want sg-cp", got)
	}
	if got := controlPlaneSGFrom(res[:2]); got != "" {
		t.Errorf("no control-plane group: got %q, want empty", got)
	}
}
