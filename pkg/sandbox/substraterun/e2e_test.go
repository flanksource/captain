// Substrate runs against a live cluster: a run's messages far past what Substrate keeps of a
// process's output reach its caller through the run's outbox, and its host calls are answered.
package substraterun

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/promptrun"
	"github.com/flanksource/captain/pkg/promptrun/remoterun"
	"github.com/flanksource/captain/pkg/substrate/substratetest"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// outboxScript starts the environment's program, in sh: seal N seals segment N of the run's
// outbox by renaming it and notes it on the program's output, as remoterun.Outbox does.
const outboxScript = `set -e
mkdir -p ` + OutboxDir + `
seal() { mv ` + OutboxDir + `/$1.part ` + OutboxDir + `/$1.jsonl; echo "{\"kind\":\"segment\",\"seq\":$1}"; }
`

// pastTheSpool is how many 1 MiB events the run sends: more than the 10 MiB Substrate keeps of a
// process's output.
const pastTheSpool = 12

func TestARunsMessagesPastSubstratesOutputLimitReachItsCallerOnACluster(t *testing.T) {
	result, err := json.Marshal(remoterun.ResultMessage(promptrun.Result{Response: &api.Response{Text: "past the limit"}}, nil))
	require.NoError(t, err)
	require.NotContains(t, string(result), "'")
	// Each event is a segment of its own, and the result comes last.
	script := outboxScript + fmt.Sprintf(`i=1
while [ $i -le %[2]d ]; do
  { printf '{"kind":"event","iteration":1,"event":{"Kind":"tool_result","Text":"'; head -c 1048576 /dev/zero | tr '\0' x; printf '"}}\n'; } > %[1]s/$i.part
  seal $i
  i=$((i+1))
done
echo '%[3]s' > %[1]s/$i.part
seal $i
`, OutboxDir, pastTheSpool, result)

	in := clusterInput(t, script, "send more than substrate keeps of its output")
	var events, text int
	in.OnEvent = func(_ int, event ai.Event) {
		events++
		text += strings.Count(event.Text, "x")
	}

	got, err := promptrun.Run(t.Context(), in)
	require.NoError(t, err, environmentLog(err))
	assert.Equal(t, "past the limit", got.Response.Text)
	assert.Equal(t, pastTheSpool, events)
	assert.Equal(t, pastTheSpool<<20, text, "every event arrived whole")
}

func TestARunsHostCallGoesThroughItsOutboxAndItsAnswerComesBackOnACluster(t *testing.T) {
	call, err := json.Marshal(remoterun.Message{Kind: remoterun.KindHost, ID: "call-1", Name: "echo", Data: json.RawMessage(`{"word":"round trip"}`)})
	require.NoError(t, err)
	result, err := json.Marshal(remoterun.ResultMessage(promptrun.Result{Response: &api.Response{Text: "answered"}}, nil))
	require.NoError(t, err)
	require.NotContains(t, string(call)+string(result), "'")
	// The call is a segment of its own; the caller's answer comes back on the program's input,
	// and the result is sent only once that answer is the echo the caller gave.
	script := outboxScript + fmt.Sprintf(`echo '%[1]s' > %[3]s/1.part
seal 1
read -r reply
case "$reply" in
  *'"id":"call-1"'*'"output":{"echo":"round trip"}'*) ;;
  *) echo "the caller's answer was $reply" >&2; exit 1 ;;
esac
echo '%[2]s' > %[3]s/2.part
seal 2
`, call, result, OutboxDir)

	in := clusterInput(t, script, "call the host and wait for its answer")
	var calls []string
	in.HostCalls = map[string]func(context.Context, json.RawMessage) (json.RawMessage, error){
		"echo": func(_ context.Context, data json.RawMessage) (json.RawMessage, error) {
			calls = append(calls, string(data))
			return json.RawMessage(`{"echo":"round trip"}`), nil
		},
	}

	got, err := promptrun.Run(t.Context(), in)
	require.NoError(t, err, environmentLog(err))
	assert.Equal(t, "answered", got.Response.Text)
	assert.Equal(t, []string{`{"word":"round trip"}`}, calls)
}

// clusterInput is a run of script, in sh, in an environment of its own on the cluster
// substratetest.FromEnv names.
func clusterInput(t *testing.T, script, prompt string) promptrun.Input {
	cluster := substratetest.FromEnv(t)
	f := newFixture(t)
	options := map[string]any{
		"envAPI": cluster.Options.EnvAPI, "control": cluster.Options.Control, "tokenFile": cluster.Options.ControlTokenFile,
		"template": cluster.Options.Template, "command": []any{"sh", "-c", script},
		// A run that names its environment sweeps none of the cluster's others.
		"environment": "captain-e2e-" + uuid.NewString()[:8],
	}
	for key, value := range map[string]string{"atespace": cluster.Options.Atespace, "caFile": cluster.Options.CAFile, "clientCert": cluster.Options.ClientCertFile, "clientKey": cluster.Options.ClientKeyFile} {
		if value != "" {
			options[key] = value
		}
	}
	f.config.Options = options
	in := f.input(prompt)
	in.Timeout = 10 * time.Minute
	return in
}
