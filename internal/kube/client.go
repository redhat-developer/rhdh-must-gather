package kube

import (
	"errors"
	"fmt"

	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// ErrAPIGroupNotFound reports that the cluster does not serve the requested
// API group. Callers use it to tell a normal cluster state (the group is not
// installed) from a failed discovery request, which surfaces its own error.
var ErrAPIGroupNotFound = errors.New("api group not found")

type Client struct {
	Clientset kubernetes.Interface
	Dynamic   dynamic.Interface
	Discovery discovery.DiscoveryInterface
	Config    *rest.Config
}

func (c *Client) HasAPIGroup(group string) (bool, error) {
	groups, err := c.Discovery.ServerGroups()
	if err != nil {
		return false, fmt.Errorf("listing API groups: %w", err)
	}
	for _, g := range groups.Groups {
		if g.Name == group {
			return true, nil
		}
	}
	return false, nil
}

func (c *Client) PreferredVersion(group string) (string, error) {
	groups, err := c.Discovery.ServerGroups()
	if err != nil {
		return "", fmt.Errorf("listing API groups: %w", err)
	}
	for _, g := range groups.Groups {
		if g.Name == group {
			return g.PreferredVersion.Version, nil
		}
	}
	return "", fmt.Errorf("%w: %s", ErrAPIGroupNotFound, group)
}
