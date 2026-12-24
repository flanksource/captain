package api

// Transcript sources are the session sources whose rows are backed by a
// transcript file Captain ingests: the logs the claude and codex agents write,
// the one Captain writes itself for an API-mode run, whose provider keeps
// no log of its own, and the one Captain mirrors from an Amp orb thread.
const (
	TranscriptSourceClaude = "claude"
	TranscriptSourceCodex  = "codex"
	TranscriptSourceAPI    = "api"
	TranscriptSourceAmp    = "amp"
)

// IsTranscriptSource reports whether a session source names a transcript file.
func IsTranscriptSource(source string) bool {
	switch source {
	case TranscriptSourceClaude, TranscriptSourceCodex, TranscriptSourceAPI, TranscriptSourceAmp:
		return true
	default:
		return false
	}
}

// TranscriptFormat is the file format a transcript is written in, which selects
// its parser. It is distinct from the source, which names whose session it is.
type TranscriptFormat string

const (
	FormatClaude TranscriptFormat = "claude"
	FormatCodex  TranscriptFormat = "codex"
)

// FormatOf is the format a source's transcripts are written in. An API
// transcript is written in Claude Code's format: the content blocks of an API
// exchange are the ones a Claude transcript records. An Amp thread is mirrored
// in the same format.
func FormatOf(source string) TranscriptFormat {
	if source == TranscriptSourceAPI || source == TranscriptSourceAmp {
		return FormatClaude
	}
	return TranscriptFormat(source)
}
