package adapters

import (
	"os"
	"testing"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
)

func TestRedisFields(t *testing.T) {
	body := "cluster_state:ok\r\ncluster_slots_assigned:16384\r\ncluster_slots_ok:16384\r\ncluster_slots_pfail:0\r\ncluster_slots_fail:0\r\ncluster_known_nodes:6\r\ncluster_size:3\r\n"
	v, err := redisValues(body, "role:slave\r\nmaster_link_status:down\r\nmaster_host:private\r\n")
	if err != nil || len(v) != 9 || v["link"] != "down" || v["master_host"] != "" {
		t.Fatal(v, err)
	}
	if _, err := redisValues(body, "role:slave"); err == nil {
		t.Fatal("missing link")
	}
	if _, err := redisValues(body+"cluster_state:ok", "role:master"); err == nil {
		t.Fatal("duplicate field")
	}
	if _, err := RedisNode("demo", "cache", "example.org:6379", "", "", false); err == nil {
		t.Fatal("unprotected remote")
	}
	reader, err := RedisNode("demo", "cache", "127.0.0.1:6379", "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reader(t.Context(), agent.Query{}); err != agent.ErrDenied {
		t.Fatal(err)
	}
}

// TestDisposableCluster is activated only by scripts/redis-cluster.sh inside
// the private network namespace. The port and target cannot come from a user.
func TestDisposableCluster(t *testing.T) {
	want := os.Getenv("KEA_DISPOSABLE_CLUSTER_EXPECT")
	if want == "" {
		t.Skip("run scripts/redis-cluster.sh")
	}
	read, err := RedisNode("demo", "cache", "127.0.0.1:7000", "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	r, err := skills.Catalog(nil, skills.Redis(read))
	if err != nil {
		t.Fatal(err)
	}
	task, err := r.Start("test", agent.Owner{Tenant: "demo", Actor: "operator"}, agent.Input{Skill: "redis", Ref: "cache"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := (agent.Engine{Registry: r}).Run(t.Context(), task, nil)
	if err != nil || got.Next.Reason != want {
		t.Fatal(got.Next, err)
	}
	v := got.Task.Steps[0].Fact.Values
	t.Logf("result=%s nodes=%s assigned=%s ok=%s state=%s", want, v["nodes"], v["assigned"], v["ok"], v["state"])
	if want == "slots_covered" && (v["nodes"] != "3" || v["ok"] != "16384") {
		t.Fatal("partial topology")
	}
}
