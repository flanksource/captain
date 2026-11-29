package codexconfig

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var captainArgv = []string{"/usr/local/bin/captain", "hook", "monitor", "notify", "--provider", "codex"}

const captainNotifyLine = `notify = ["/usr/local/bin/captain","hook","monitor","notify","--provider","codex"]`

func useTempConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".codex", "config.toml")
	if content != "" {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	}
	SetPathForTesting(path)
	t.Cleanup(func() { SetPathForTesting("") })
	return path
}

func TestReadNotify(t *testing.T) {
	path := useTempConfig(t, "model = \"gpt-5\"\n"+captainNotifyLine+"\n")
	gotPath, argv, err := ReadNotify()
	require.NoError(t, err)
	assert.Equal(t, path, gotPath)
	assert.Equal(t, captainArgv, argv)

	missing := useTempConfig(t, "")
	gotPath, argv, err = ReadNotify()
	require.NoError(t, err)
	assert.Equal(t, missing, gotPath)
	assert.Nil(t, argv)
}

func TestRemoveNotify(t *testing.T) {
	t.Run("removes captain's notify line and keeps the rest byte-for-byte", func(t *testing.T) {
		content := "# my codex config\nmodel = \"gpt-5\"\n" + captainNotifyLine + "\n\n[profiles.fast]\nmodel = \"gpt-5-mini\"\n"
		path := useTempConfig(t, content)
		change, err := RemoveNotify()
		require.NoError(t, err)
		assert.Equal(t, NotifyChange{Path: path, Action: NotifyRemoved}, change)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "# my codex config\nmodel = \"gpt-5\"\n\n[profiles.fast]\nmodel = \"gpt-5-mini\"\n", string(data))
	})

	t.Run("leaves a foreign notify program in place", func(t *testing.T) {
		content := "notify = [\"/bin/notify-send\"]\n"
		path := useTempConfig(t, content)
		change, err := RemoveNotify()
		require.NoError(t, err)
		assert.Equal(t, NotifyChange{Path: path, Action: NotifyForeign, Current: []string{"/bin/notify-send"}}, change)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, content, string(data))
	})

	t.Run("reports nothing to remove without a notify or a config file", func(t *testing.T) {
		path := useTempConfig(t, "model = \"gpt-5\"\n")
		change, err := RemoveNotify()
		require.NoError(t, err)
		assert.Equal(t, NotifyChange{Path: path, Action: NotifyUnchanged}, change)

		missing := useTempConfig(t, "")
		change, err = RemoveNotify()
		require.NoError(t, err)
		assert.Equal(t, NotifyChange{Path: missing, Action: NotifyUnchanged}, change)
		assert.NoFileExists(t, missing)
	})
}

func TestSetNotify(t *testing.T) {
	t.Run("creates a missing config file", func(t *testing.T) {
		path := useTempConfig(t, "")
		result, err := SetNotify(captainArgv)
		require.NoError(t, err)
		assert.Equal(t, NotifyChange{Path: path, Action: NotifyCreated}, result)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, captainNotifyLine+"\n", string(data))
	})

	t.Run("inserts above the first table preserving comments", func(t *testing.T) {
		content := "# my codex config\nmodel = \"gpt-5\"\n\n[profiles.fast]\nmodel = \"gpt-5-mini\"\n"
		path := useTempConfig(t, content)
		_, err := SetNotify(captainArgv)
		require.NoError(t, err)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t,
			"# my codex config\nmodel = \"gpt-5\"\n\n"+captainNotifyLine+"\n\n[profiles.fast]\nmodel = \"gpt-5-mini\"\n",
			string(data))
	})

	t.Run("appends to a table-free config", func(t *testing.T) {
		path := useTempConfig(t, "model = \"gpt-5\"\n")
		_, err := SetNotify(captainArgv)
		require.NoError(t, err)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "model = \"gpt-5\"\n"+captainNotifyLine+"\n", string(data))
	})

	t.Run("existing captain notify is idempotent", func(t *testing.T) {
		path := useTempConfig(t, captainNotifyLine+"\n")
		result, err := SetNotify(captainArgv)
		require.NoError(t, err)
		assert.Equal(t, NotifyUnchanged, result.Action)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, captainNotifyLine+"\n", string(data))
	})

	t.Run("captain notify at another path is updated in place", func(t *testing.T) {
		path := useTempConfig(t, "# keep\nnotify = [\"/old/captain\",\"hook\",\"monitor\",\"notify\",\"--provider\",\"codex\"]\n")
		result, err := SetNotify(captainArgv)
		require.NoError(t, err)
		assert.Equal(t, NotifyUpdated, result.Action)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "# keep\n"+captainNotifyLine+"\n", string(data))
	})

	t.Run("a foreign notify program is reported and left in place", func(t *testing.T) {
		content := "notify = [\"/usr/bin/terminal-notifier\", \"turn-ended\"]\n"
		path := useTempConfig(t, content)
		change, err := SetNotify(captainArgv)
		require.NoError(t, err)
		assert.Equal(t, NotifyChange{Path: path, Action: NotifyForeign, Current: []string{"/usr/bin/terminal-notifier", "turn-ended"}}, change)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, content, string(data))
	})

	t.Run("invalid TOML fails loudly", func(t *testing.T) {
		useTempConfig(t, "model = [unclosed\n")
		_, err := SetNotify(captainArgv)
		require.ErrorContains(t, err, "parse")
	})

	t.Run("multi-line captain notify fails loudly", func(t *testing.T) {
		useTempConfig(t, "notify = [\n  \"/old/captain\", \"hook\", \"monitor\", \"notify\",\n]\n")
		_, err := SetNotify(captainArgv)
		require.ErrorContains(t, err, "manually")
	})

	t.Run("non-captain argv is refused", func(t *testing.T) {
		useTempConfig(t, "")
		_, err := SetNotify([]string{"/bin/echo"})
		require.ErrorContains(t, err, "non-captain")
	})

	t.Run("legacy captain notify is upgraded to captain-hook", func(t *testing.T) {
		path := useTempConfig(t, captainNotifyLine+"\n")
		result, err := SetNotify([]string{"/usr/local/bin/captain-hook", "codex", "notify"})
		require.NoError(t, err)
		assert.Equal(t, NotifyUpdated, result.Action)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, `notify = ["/usr/local/bin/captain-hook","codex","notify"]`+"\n", string(data))
	})
}
