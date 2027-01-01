// Command ec2_asg rate limits /healthz together with the other instances of an
// AWS EC2 auto scaling group.
//
//	PEER_SECRET=example go run ./examples/cmd/ec2_asg
//
// Run it on the instances of the group. Their role needs the
// ec2:DescribeInstances permission, and their security group must let them
// reach each other on the port.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ec2"

	"github.com/npxcomplete/caches/examples/internal/server"
	"github.com/npxcomplete/caches/src/peers/ec2_asg"
)

func main() {
	group := flag.String("group", "", "auto scaling group name, defaults to that of the current instance")
	options := server.ParseFlags()

	// The region is that of the instance, unless configured otherwise.
	aws, err := config.LoadDefaultConfig(context.Background(), config.WithEC2IMDSRegion())
	if err != nil {
		log.Fatal(err)
	}
	discovery, err := ec2_asg.New(ec2_asg.Options{
		EC2:   ec2.NewFromConfig(aws),
		Port:  options.Port,
		Group: *group,
	})
	if err != nil {
		log.Fatal(err)
	}
	if err := server.Run(options, discovery, http.NewServeMux()); err != nil {
		log.Fatal(err)
	}
}
