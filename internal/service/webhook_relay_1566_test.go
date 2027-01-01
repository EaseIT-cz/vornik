package service

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
)

// GitHub #1566: on a cluster from the shipped files the webhook node ran a
// build without the relay. It answered 202 and filed the task in a database
// that no worker reads. Such a node must not start.
func TestWebhookRelay1566_ANodeThatCannotRelayDoesNotStart(t *testing.T) {
	relay := config.RelayConfig{Upstream: "https://w:8443", ClientCert: "c", ClientKey: "k", CA: "ca"}
	c := &Container{Config: &config.Config{Node: config.NodeConfig{Profile: "webhook", Relay: relay}}}
	client, err := c.newWebhookRelay()
	if client != nil || err == nil || !strings.Contains(err.Error(), "Enterprise") {
		t.Fatalf("client %v, err %v; want a refusal that names the edition", client, err)
	}
	for _, profile := range []string{"", "all", "ui", "worker"} {
		c := &Container{Config: &config.Config{Node: config.NodeConfig{Profile: profile}}}
		if client, err := c.newWebhookRelay(); client != nil || err != nil {
			t.Errorf("profile %q relays nothing and starts; got %v, %v", profile, client, err)
		}
	}
}
