package service

import (
	"errors"
	"fmt"

	"vornik.io/vornik/internal/contracts"
)

// newWebhookRelay builds the client that passes verified webhooks to a worker,
// on a node that serves webhooks and runs no workers; elsewhere it is nil. The
// client is part of the Enterprise clustering provider. Without it the node
// would answer 202 and file the task in its own database, which no worker
// reads, so it does not start (GitHub #1566).
func (c *Container) newWebhookRelay() (contracts.WebhookRelayClient, error) {
	if !c.capabilities().RelayMode {
		return nil, nil
	}
	if c.providers.Clustering == nil {
		return nil, errors.New("this node serves webhooks and runs no workers, so it must relay them, and only the Enterprise Edition relays: run the Enterprise build here, or serve webhooks on a node that runs workers")
	}
	client, err := c.providers.Clustering.NewWebhookRelayClient(c.Config.Node.Relay)
	if err != nil {
		return nil, fmt.Errorf("build webhook relay client: %w", err)
	}
	return client, nil
}
