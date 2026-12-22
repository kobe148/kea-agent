// Package adapters contains optional read-only integrations. Their operators
// bind one resource to one destination before accepting any incoming task.
package adapters

import (
	"context"
	"crypto/tls"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
	"github.com/redis/go-redis/v9"
)

// RedisNode accepts an operator-configured address, never a model-generated
// command or redirect. A single-node client does not follow cluster topology.
// Optional authentication is independent of the task's bearer credential.
func RedisNode(tenant, ref, addr, username, password string, secure bool) (skills.Reader, error) {
	host, port, err := net.SplitHostPort(addr)
	n, parseErr := strconv.ParseUint(port, 10, 16)
	if err != nil || parseErr != nil || n == 0 || host == "" || tenant == "" || ref == "" || username != "" && password == "" {
		return nil, agent.ErrPolicy
	}
	var tlsConfig *tls.Config
	if secure {
		tlsConfig = &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	} else {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.IsLoopback() {
			return nil, agent.ErrPolicy
		}
	}
	return func(ctx context.Context, q agent.Query) (agent.Fact, error) {
		if q.Owner.Tenant != tenant || q.Input.Ref != ref || q.Input.Skill != "redis" || q.Tool != "cluster_view" {
			return agent.Fact{}, agent.ErrDenied
		}
		c := redis.NewClient(&redis.Options{Addr: addr, Username: username, Password: password, TLSConfig: tlsConfig, Protocol: 2, DisableIdentity: true,
			MaxRetries: -1, DialerRetries: 1, DialTimeout: time.Second, ReadTimeout: time.Second, WriteTimeout: time.Second, ContextTimeoutEnabled: true,
			PoolSize: 1, MaxActiveConns: 1, PipelinePoolSize: -1})
		defer c.Close()
		cluster, err := c.ClusterInfo(ctx).Result()
		if err != nil {
			return agent.Fact{}, agent.ErrUnavailable
		}
		replication, err := c.Info(ctx, "replication").Result()
		if err != nil {
			return agent.Fact{}, agent.ErrUnavailable
		}
		values, err := redisValues(cluster, replication)
		if err != nil {
			return agent.Fact{}, err
		}
		values["observed"] = time.Now().UTC().Format(time.RFC3339Nano)
		return agent.Fact{Tenant: tenant, Ref: ref, Tool: "cluster_view", Source: "redis/node-v1", Values: values}, nil
	}, nil
}

// Select fields before persisting any data. Do not expose IPs, raw INFO,
// replication IDs, client names or credentials to the model or the API.
func redisValues(cluster, replication string) (map[string]string, error) {
	if len(cluster) > 64<<10 || len(replication) > 64<<10 {
		return nil, agent.ErrLimit
	}
	keys := map[string]string{"cluster_state": "state", "cluster_slots_assigned": "assigned", "cluster_slots_ok": "ok",
		"cluster_slots_pfail": "pfail", "cluster_slots_fail": "fail", "cluster_known_nodes": "nodes", "cluster_size": "primaries"}
	v := make(map[string]string)
	for i, body := range []string{cluster, replication} {
		if i == 1 {
			keys = map[string]string{"role": "role", "master_link_status": "link"}
		}
		for line := range strings.SplitSeq(body, "\n") {
			key, value, ok := strings.Cut(strings.TrimSuffix(line, "\r"), ":")
			if name := keys[key]; ok && name != "" {
				if _, dup := v[name]; dup {
					return nil, agent.ErrEvidence
				}
				v[name] = value
			}
		}
	}
	if v["role"] == "master" {
		if _, exists := v["link"]; exists {
			return nil, agent.ErrEvidence
		}
		v["link"] = "na"
	}
	if len(v) != 9 {
		return nil, agent.ErrEvidence
	}
	return v, nil
}
