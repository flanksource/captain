// A substrate run against a live cluster: a run's messages far past what Substrate keeps of a
// process's output reach its caller through the run's outbox.
package substraterun

import (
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

// pastTheSpool is how many 1 MiB events the run sends: more than the 10 MiB Substrate keeps of a
// process's output.
const pastTheSpool = 12

func TestARunsMessagesPastSubstratesOutputLimitReachItsCallerOnACluster(t *testing.T) {
	cluster := substratetest.FromEnv(t)
	result, err := json.Marshal(remoterun.ResultMessage(promptrun.Result{Response: &api.Response{Text: "past the limit"}}, nil))
	require.NoError(t, err)
	require.NotContains(t, string(result), "'")
	// The environment's program, in sh: each event is a segment of its own, sealed by renaming
	// and noted on its output, as remoterun.Outbox does, and the result comes last.
	script := fmt.Sprintf(`set -e
mkdir -p %[1]s
seal() { mv %[1]s/$1.part %[1]s/$1.jsonl; echo "{\"kind\":\"segment\",\"seq\":$1}"; }
i=1
while [ $i -le %[2]d ]; do
  { printf '{"kind":"event","iteration":1,"event":{"Kind":"tool_result","Text":"'; head -c 1048576 /dev/zero | tr '\0' x; printf '"}}\n'; } > %[1]s/$i.part
  seal $i
  i=$((i+1))
done
echo '%[3]s' > %[1]s/$i.part
seal $i
`, OutboxDir, pastTheSpool, result)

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
	in := f.input("send more than substrate keeps of its output")
	in.Timeout = 10 * time.Minute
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
