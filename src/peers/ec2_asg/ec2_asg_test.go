package ec2_asg

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/stretchr/testify/assert"
)

const response = `<DescribeInstancesResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/">
<reservationSet><item><instancesSet><item>%s</item></instancesSet></item></reservationSet>%s</DescribeInstancesResponse>`

// The real SDK clients, against fake EC2 and metadata services.
func fakeAWS(t *testing.T, tag string) (*ec2.Client, *imds.Client) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Nil(t, r.ParseForm())
		assert.Equal(t, "DescribeInstances", r.Form.Get("Action"))
		if id := r.Form.Get("InstanceId.1"); id != "" {
			assert.Equal(t, "i-self", id)
			fmt.Fprintf(w, response, "<tagSet><item><key>"+tag+"</key><value>web</value></item></tagSet>", "")
			return
		}
		assert.Equal(t, "tag:aws:autoscaling:groupName", r.Form.Get("Filter.1.Name"))
		assert.Equal(t, "web", r.Form.Get("Filter.1.Value.1"))
		assert.Equal(t, "instance-state-name", r.Form.Get("Filter.2.Name"))
		assert.Equal(t, "running", r.Form.Get("Filter.2.Value.1"))
		if r.Form.Get("NextToken") == "" {
			fmt.Fprintf(w, response, "<privateIpAddress>10.0.0.1</privateIpAddress>", "<nextToken>more</nextToken>")
		} else {
			fmt.Fprintf(w, response, "<ipv6Address>fd00::2</ipv6Address>", "")
		}
	}))
	t.Cleanup(api.Close)
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest/api/token":
			w.Header().Set("X-Aws-Ec2-Metadata-Token-Ttl-Seconds", "300")
			fmt.Fprint(w, "token")
		case "/latest/meta-data/instance-id":
			fmt.Fprint(w, "i-self")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(metadata.Close)
	return ec2.New(ec2.Options{
		Region: "eu-west-1", BaseEndpoint: aws.String(api.URL), Credentials: aws.AnonymousCredentials{},
	}), imds.New(imds.Options{Endpoint: metadata.URL, ClientEnableState: imds.ClientEnabled})
}

func Test_FindsOwnGroup(t *testing.T) {
	// Given an instance of an auto scaling group, and no configured group name
	client, metadata := fakeAWS(t, groupTag)
	d, err := New(Options{EC2: client, Metadata: metadata, Port: 80})
	assert.Nil(t, err)
	// When looking for peers, repeatedly
	// Then the group is worked out from the instance itself, and all of its running
	// instances are found, across pages of results and in IPv6 only subnets
	for i := 0; i < 2; i++ {
		found, err := d.Peers(context.Background())
		assert.Nil(t, err)
		assert.Equal(t, []string{"10.0.0.1:80", "[fd00::2]:80"}, found)
	}
}

func Test_NamedGroup(t *testing.T) {
	// Given a configured group name
	client, _ := fakeAWS(t, "")
	d, err := New(Options{EC2: client, Group: "web", Port: 80})
	assert.Nil(t, err)
	// When looking for peers
	found, err := d.Peers(context.Background())
	// Then that group is used, without need for the instance metadata service
	assert.Nil(t, err)
	assert.Equal(t, 2, len(found))
}

func Test_InstanceWithoutGroup(t *testing.T) {
	// Given an instance that is not in an auto scaling group
	client, metadata := fakeAWS(t, "Name")
	d, err := New(Options{EC2: client, Metadata: metadata, Port: 80})
	assert.Nil(t, err)
	// When looking for peers
	// Then it is an error, rather than silently limiting without peers
	_, err = d.Peers(context.Background())
	assert.NotNil(t, err)
}
