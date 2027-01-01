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
	d, err := New(Options{Name: "api.internal", Port: 80, Resolver: fakeResolver{}})
	assert.Nil(t, err)
	found, err := d.Peers(context.Background())
	assert.Nil(t, err)
	assert.Equal(t, []string{"10.0.0.1:80", "[fd00::1]:80"}, found)
}

func Test_ServiceRecords(t *testing.T) {
	d, err := New(Options{Name: "api", Resolver: fakeResolver{}})
	assert.Nil(t, err)
	found, err := d.Peers(context.Background())
	assert.Nil(t, err)
	assert.Equal(t, []string{"a.api:81", "b.api:82"}, found)
}

func Test_Failures(t *testing.T) {
	d, err := New(Options{Name: "missing", Port: 80, Resolver: fakeResolver{}})
	assert.Nil(t, err)
	_, err = d.Peers(context.Background())
	assert.NotNil(t, err)
	_, err = New(Options{Port: 80})
	assert.NotNil(t, err)
}
