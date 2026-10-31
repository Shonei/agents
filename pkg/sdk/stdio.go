package sdk

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/charmbracelet/glamour"
	"github.com/fatih/color"
)

const (
	initialScannerBufSize = 64 * 1024
	maxScannerBufSize     = 1024 * 1024
	maxToolInputPreview   = 100
)

// StdIOOptions configures the standard terminal IO implementation.
type StdIOOptions struct {
	In            io.Reader
	Out           io.Writer
	ErrOut        io.Writer
	HideThinking  bool
	HideGrounding bool
	Quiet         bool
}

// StdIO implements IO for interactive terminal sessions using standard streams,
// ANSI colors, and Glamour markdown rendering.
type StdIO struct {
	in            io.Reader
	out           io.Writer
	errOut        io.Writer
	scanner       *bufio.Scanner
	hideThinking  bool
	hideGrounding bool
	quiet         bool
}

// NewStdIO constructs a standard terminal IO implementation.
// Nil streams default to os.Stdin, os.Stdout, and os.Stderr respectively.
func NewStdIO(opts StdIOOptions) *StdIO {
	in := opts.In
	if in == nil {
		in = os.Stdin
	}

	out := opts.Out
	if out == nil {
		out = os.Stdout
	}

	errOut := opts.ErrOut
	if errOut == nil {
		errOut = os.Stderr
	}

	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, initialScannerBufSize), maxScannerBufSize)

	return &StdIO{
		in:            in,
		out:           out,
		errOut:        errOut,
		scanner:       scanner,
		hideThinking:  opts.HideThinking,
		hideGrounding: opts.HideGrounding,
		quiet:         opts.Quiet,
	}
}

func (s *StdIO) ChatStarted() {
	if s.quiet {
		return
	}

	fmt.Fprintln(s.out, "Chat started. Press Ctrl+C to exit.")
}

func (s *StdIO) ReadUserMessage() (string, error) {
	var userInput string

	fmt.Fprint(s.out, "\n> ")
	for {
		nextMessage, err := s.readLine()
		if err != nil {
			return "", fmt.Errorf("error reading input: %w", err)
		}

		if nextMessage == "" {
			break
		}

		userInput += nextMessage + "\n"
		fmt.Fprint(s.out, "> ")
	}

	return userInput, nil
}

func (s *StdIO) ConfirmTool(conf ToolConfirmation) (ToolExecutionChoice, error) {
	headerColor := color.New(color.FgYellow, color.Bold)
	detailColor := color.New(color.FgCyan)

	if conf.AutoConfirmed {
		if conf.AutoPrompt != "" {
			headerColor.Fprintf(s.out, "\n%s\n", conf.AutoPrompt)
			s.printConfirmationDetails(detailColor, conf.Details)
		}

		return ToolExecutionYes, nil
	}

	if conf.Prompt != "" {
		headerColor.Fprintf(s.out, "\n%s\n", conf.Prompt)
	}
	s.printConfirmationDetails(detailColor, conf.Details)

	headerColor.Fprint(s.out, "Execute this tool? ")
	headerColor.Fprint(s.out, "[Y]es / [S]kip / [A]bort: ")

	line, err := s.readLine()
	if err != nil {
		return ToolExecutionAbort, err
	}

	input := strings.ToLower(strings.TrimSpace(line))
	answer := ToolExecutionUnknown

	switch input {
	case "y", "yes":
		answer = ToolExecutionYes
	case "s", "skip":
		answer = ToolExecutionSkip
	case "a", "abort":
		answer = ToolExecutionAbort
	}

	fmt.Fprintln(s.out)

	return answer, nil
}

func (s *StdIO) printConfirmationDetails(c *color.Color, details []ToolConfirmationDetail) {
	maxKeyLen := 0
	for _, d := range details {
		if len(d.Key) > maxKeyLen {
			maxKeyLen = len(d.Key)
		}
	}

	for _, d := range details {
		if d.Key == "" {
			c.Fprintf(s.out, "  %s\n", d.Value)

			continue
		}

		padding := strings.Repeat(" ", maxKeyLen-len(d.Key))
		c.Fprintf(s.out, "  %s:%s %s\n", d.Key, padding, d.Value)
	}
}

func (s *StdIO) Usage(usage Usage) {
	if s.quiet {
		return
	}

	fmt.Fprintf(s.out, "Usage: %d input tokens, %d output tokens\n", usage.InputTokens, usage.OutputTokens)
}

func (s *StdIO) Thinking(text string) {
	if s.quiet || s.hideThinking {
		return
	}

	color.New(color.FgHiBlue, color.Italic).Fprint(s.out, "Thinking: ")
	s.renderMarkdown(text)
}

func (s *StdIO) AssistantMessage(text string) {
	if s.quiet {
		return
	}

	color.New(color.FgBlue, color.Bold).Fprint(s.out, "Assistant: ")
	s.renderMarkdown(text)
}

func (s *StdIO) ImageSaved(fileName string) {
	if s.quiet {
		return
	}

	color.New(color.FgBlue, color.Bold).Fprint(s.out, "CLI:\n")
	fmt.Fprintf(s.out, "\tImage saved to %s\n", fileName)
}

func (s *StdIO) Grounding(g *GroundingMetadata) {
	if s.quiet || s.hideGrounding || g == nil {
		return
	}

	hasContent := len(g.WebSearchQueries) > 0 || len(g.Sources) > 0 || len(g.RetrievedURLs) > 0
	if !hasContent {
		return
	}

	header := color.New(color.FgMagenta, color.Bold)
	body := color.New(color.FgMagenta)

	if len(g.Tools) > 0 {
		header.Fprintf(s.out, "Web tools (%s):\n", strings.Join(g.Tools, ", "))
	} else {
		header.Fprintln(s.out, "Web tools:")
	}

	if len(g.WebSearchQueries) > 0 {
		body.Fprintf(s.out, "  Search queries: %s\n", strings.Join(g.WebSearchQueries, ", "))
	}

	if len(g.Sources) > 0 {
		body.Fprintln(s.out, "  Sources:")
		for i, src := range g.Sources {
			label := src.Title
			if label == "" {
				label = src.URI
			}
			body.Fprintf(s.out, "    %d. %s (%s)\n", i+1, label, src.URI)
		}
	}

	if len(g.RetrievedURLs) > 0 {
		body.Fprintln(s.out, "  Retrieved URLs:")
		for _, u := range g.RetrievedURLs {
			if u.Status != "" {
				body.Fprintf(s.out, "    - %s [%s]\n", u.URL, u.Status)
			} else {
				body.Fprintf(s.out, "    - %s\n", u.URL)
			}
		}
	}
}

func (s *StdIO) ToolCall(name string, input map[string]any) {
	if s.quiet {
		return
	}

	color.New(color.FgCyan, color.Bold).Fprint(s.out, "Tool Call: ")
	color.New(color.FgCyan).Fprintf(s.out, "%s\n", name)

	inputBytes, _ := json.Marshal(input)
	preview := inputBytes[:min(len(inputBytes), maxToolInputPreview)]
	color.New(color.FgCyan).Fprintf(s.out, "Tool Input:  %s\n\n", preview)
}

func (s *StdIO) Compacting(inputTokens, budget, evictedCount, totalCount int) {
	if s.quiet {
		return
	}

	color.New(color.FgYellow, color.Bold).Fprintf(
		s.out,
		"Compacting conversation: %d tokens > %d budget, summarizing %d/%d messages\n",
		inputTokens, budget, evictedCount, totalCount,
	)
}

func (s *StdIO) RouteHandoff(from, to string, pick RouteSelection) {
	if s.quiet {
		return
	}

	c := color.New(color.FgYellow, color.Bold)
	reason := strings.TrimSpace(pick.Reason)
	if reason == "" {
		c.Fprintf(s.out, "Handoff: %s -> %s (confidence %.2f)\n", from, to, pick.Confidence)

		return
	}

	c.Fprintf(s.out, "Handoff: %s -> %s (confidence %.2f) -- %s\n",
		from, to, pick.Confidence, reason)
}

func (s *StdIO) Warn(format string, args ...any) {
	color.New(color.FgYellow, color.Bold).Fprintf(s.errOut, "Warning: "+format+"\n", args...)
}

func (s *StdIO) readLine() (string, error) {
	s.scanner.Scan()

	return s.scanner.Text(), s.scanner.Err()
}

func (s *StdIO) renderMarkdown(text string) {
	out, err := glamour.Render(text, "dark")
	if err != nil {
		fmt.Fprintln(s.out, text)

		return
	}

	fmt.Fprint(s.out, out)
}
