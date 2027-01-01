// Package ec2_asg discovers the members of an AWS EC2 auto scaling group.
//
// It relies on the aws:autoscaling:groupName tag, which AWS maintains on every
// instance of a group, so ec2:DescribeInstances is the only IAM permission
// needed.
package ec2_asg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

const groupTag = "aws:autoscaling:groupName"

// MetadataAPI is the subset of *imds.Client that is used.
type MetadataAPI interface {
	GetMetadata(ctx context.Context, in *imds.GetMetadataInput, opts ...func(*imds.Options)) (*imds.GetMetadataOutput, error)
}

// Options configures New.
type Options struct {
	// EC2 is normally an *ec2.Client for the region of the group.
	EC2 ec2.DescribeInstancesAPIClient
	// Port that members listen on.
	Port int
	// Group is the auto scaling group name. When empty it is the group that
	// the current instance belongs to.
	Group string
	// Metadata identifies the current instance, it is only used when Group is
	// empty. Defaults to the EC2 instance metadata service.
	Metadata MetadataAPI
}

// Discovery implements peers.Discoverer.
type Discovery struct {
	options Options

	mut   sync.Mutex
	group string
}

// New returns a discoverer for the running instances of an auto scaling group.
func New(options Options) (*Discovery, error) {
	if options.EC2 == nil {
		return nil, errors.New("ec2_asg: EC2 is required")
	}
	if options.Port < 1 || options.Port > 65535 {
		return nil, errors.New("ec2_asg: Port is out of range")
	}
	if options.Metadata == nil {
		options.Metadata = imds.New(imds.Options{})
	}
	return &Discovery{options: options, group: options.Group}, nil
}

// see peers.Discoverer for contract
func (d *Discovery) Peers(ctx context.Context) ([]string, error) {
	group, err := d.groupName(ctx)
	if err != nil {
		return nil, err
	}
	var found []string
	pages := ec2.NewDescribeInstancesPaginator(d.options.EC2, &ec2.DescribeInstancesInput{
		Filters: []types.Filter{
			{Name: aws.String("tag:" + groupTag), Values: []string{group}},
			{Name: aws.String("instance-state-name"), Values: []string{"running"}},
		},
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return found, fmt.Errorf("ec2_asg: listing group %q: %w", group, err)
		}
		for _, instance := range instances(page) {
			host := aws.ToString(instance.PrivateIpAddress)
			if host == "" { // IPv6 only subnet
				host = aws.ToString(instance.Ipv6Address)
			}
			if host != "" {
				found = append(found, net.JoinHostPort(host, strconv.Itoa(d.options.Port)))
			}
		}
	}
	return found, nil
}

// groupName finds the group of the current instance and remembers it.
func (d *Discovery) groupName(ctx context.Context) (string, error) {
	d.mut.Lock()
	defer d.mut.Unlock()
	if d.group != "" {
		return d.group, nil
	}
	metadata, err := d.options.Metadata.GetMetadata(ctx, &imds.GetMetadataInput{Path: "instance-id"})
	if err != nil {
		return "", fmt.Errorf("ec2_asg: reading instance id: %w", err)
	}
	defer metadata.Content.Close()
	raw, err := io.ReadAll(metadata.Content)
	if err != nil {
		return "", fmt.Errorf("ec2_asg: reading instance id: %w", err)
	}
	id := strings.TrimSpace(string(raw))
	self, err := d.options.EC2.DescribeInstances(ctx, &ec2.DescribeInstancesInput{InstanceIds: []string{id}})
	if err != nil {
		return "", fmt.Errorf("ec2_asg: describing %s: %w", id, err)
	}
	for _, instance := range instances(self) {
		for _, tag := range instance.Tags {
			if aws.ToString(tag.Key) == groupTag {
				d.group = aws.ToString(tag.Value)
			}
		}
	}
	if d.group == "" {
		return "", fmt.Errorf("ec2_asg: instance %s is not in an auto scaling group", id)
	}
	return d.group, nil
}

func instances(page *ec2.DescribeInstancesOutput) (all []types.Instance) {
	for _, reservation := range page.Reservations {
		all = append(all, reservation.Instances...)
	}
	return all
}
