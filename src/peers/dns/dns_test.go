package dns

import (
	"context"
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
)

type fakeResolver struct{}

func (fakeResolver) LookupHost(_ context.Context, host string) ([]string, error) {
	if host != "api.internal" {
		return nil, &net.DNSError{IsNotFound: true}
	}
	return []string{"10.0.0.1", "fd00::1"}, nil
}

func (fakeResolver) LookupSRV(_ context.Context, service, proto, name string) (string, []*net.SRV, error) {
	return "", []*net.SRV{{Target: "a." + name + ".", Port: 81}, {Target: "b." + name + ".", Port: 82}}, nil
}

func Test_HostRecords(t *testing.T) {
	// Given a DNS record that lists the addresses of all peers
	d, err := New(Options{Name: "api.internal", Port: 80, Resolver: fakeResolver{}})
	assert.Nil(t, err)
	// When looking for peers
	found, err := d.Peers(context.Background())
	assert.Nil(t, err)
	// Then each address is a peer on the configured port, for IPv4 and IPv6 alike
	assert.Equal(t, []string{"10.0.0.1:80", "[fd00::1]:80"}, found)
}

func Test_ServiceRecords(t *testing.T) {
	// Given a service record, which is used when no port is configured
	d, err := New(Options{Name: "api", Resolver: fakeResolver{}})
	assert.Nil(t, err)
	// When looking for peers
	found, err := d.Peers(context.Background())
	assert.Nil(t, err)
	// Then the record supplies the ports, so that peers can use different ones
	assert.Equal(t, []string{"a.api:81", "b.api:82"}, found)
}

func Test_Failures(t *testing.T) {
	// Given a record that does not exist
	d, err := New(Options{Name: "missing", Port: 80, Resolver: fakeResolver{}})
	assert.Nil(t, err)
	// When looking for peers
	// Then it is an error, and not mistaken for a cluster without peers
	_, err = d.Peers(context.Background())
	assert.NotNil(t, err)
	// When no record is configured
	// Then that is reported at startup
	_, err = New(Options{Port: 80})
	assert.NotNil(t, err)
}
