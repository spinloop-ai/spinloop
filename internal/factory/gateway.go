package factory

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

// gatewayTimeout bounds one health check: the check is the gateway's
// liveness and nothing else, so it gets a short bound — a gateway that
// hangs is as gone as one that refuses.
var gatewayTimeout = 10 * time.Second

// Health is the run's one contact with the fleet: whether the gateway it
// dispatches to answers. The run reads no topology from the gateway and
// holds no fact about the fleet's nodes — the gateway routes each agent's
// requests by the model they name — so the health check is the whole of
// the run's knowledge that the fleet is there to serve them.
type Health interface {
	// Healthy reports whether the gateway answers. An error means the
	// gateway did not answer — the run enters its degraded state, naming
	// the gateway, and waits for it to answer again.
	Healthy(ctx context.Context) error
}

// GatewayHealth is the Health the command runs on: the gateway the run
// dispatches to, checked at its health endpoint. The gateway is the run's
// only contact with the fleet, so an error from Healthy is the gateway not
// answering, and the run degrades rather than ending, naming the gateway.
type GatewayHealth struct {
	// Gateway is the gateway's address, as the command was given it.
	Gateway string
	// Token is the gateway's bearer token, resolved by the caller.
	Token string
	// Client issues the checks; a variable so a test stands in.
	Client *http.Client
}

// NewGatewayHealth builds the health checker pointed at the gateway,
// holding the token it presents.
func NewGatewayHealth(gateway, token string) *GatewayHealth {
	return &GatewayHealth{
		Gateway: gateway,
		Token:   token,
		Client:  &http.Client{Timeout: gatewayTimeout},
	}
}

// Healthy reports whether the gateway answers its health endpoint. The
// check is liveness of the endpoint the run dispatches to, not fleet
// state: it contacts no node and reads nothing about the fleet.
func (g *GatewayHealth) Healthy(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.Gateway+"/health", nil)
	if err != nil {
		return fmt.Errorf("the gateway %s is not an address: %v", g.Gateway, err)
	}
	req.Header.Set("Authorization", "Bearer "+g.Token)
	resp, err := g.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the gateway %s answered %s", g.Gateway, resp.Status)
	}
	return nil
}
