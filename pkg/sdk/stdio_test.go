package sdk

import (
	"bytes"
	"strings"
	"testing"
)

func TestStdIO_ReadUserMessage(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "Single line",
			input:    "Hello\n\n",
			expected: "Hello\n",
		},
		{
			name:     "Multiple pasted lines",
			input:    "First line\nSecond line\nThird line\n\n",
			expected: "First line\nSecond line\nThird line\n",
		},
		{
			name:     "Empty input",
			input:    "\n",
			expected: "",
		},
		{
			name:     "Large line over 64KB",
			input:    strings.Repeat("a", 100*1024) + "\n\n",
			expected: strings.Repeat("a", 100*1024) + "\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			s := NewStdIO(StdIOOptions{
				In:  strings.NewReader(tt.input),
				Out: &out,
			})

			got, err := s.ReadUserMessage()
			if err != nil {
				t.Fatalf("ReadUserMessage() unexpected error: %v", err)
			}

			if got != tt.expected {
				t.Errorf("ReadUserMessage() = %q (len %d), want %q (len %d)", got, len(got), tt.expected, len(tt.expected))
			}

			if !strings.Contains(out.String(), "> ") {
				t.Errorf("expected prompt '> ' in output, got %q", out.String())
			}
		})
	}
}

func TestStdIO_ConfirmTool(t *testing.T) {
	testCases := []struct {
		name     string
		input    string
		expected ToolExecutionChoice
	}{
		{"Lower y", "y\n", ToolExecutionYes},
		{"Upper YES", "YES\n", ToolExecutionYes},
		{"Lower s", "s\n", ToolExecutionSkip},
		{"Upper SKIP", "SKIP\n", ToolExecutionSkip},
		{"Lower a", "a\n", ToolExecutionAbort},
		{"Upper ABORT", "ABORT\n", ToolExecutionAbort},
		{"Unknown choice", "other\n", ToolExecutionUnknown},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			s := NewStdIO(StdIOOptions{
				In:  strings.NewReader(tc.input),
				Out: &out,
			})

			got, err := s.ConfirmTool(ToolConfirmation{
				ToolName: "bash",
				Prompt:   "You are about to execute the following command:",
				Details:  []ToolConfirmationDetail{{Value: "ls -la"}},
			})
			if err != nil {
				t.Fatalf("ConfirmTool(%q) unexpected error: %v", tc.input, err)
			}

			if got != tc.expected {
				t.Errorf("ConfirmTool(%q) = %v, want %v", strings.TrimSpace(tc.input), got, tc.expected)
			}

			output := out.String()
			if !strings.Contains(output, "You are about to execute the following command:") {
				t.Errorf("expected prompt in output, got %q", output)
			}
			if !strings.Contains(output, "ls -la") {
				t.Errorf("expected detail in output, got %q", output)
			}
		})
	}
}

func TestStdIO_ConfirmTool_AutoConfirmedAndKeyValueDetails(t *testing.T) {
	var out bytes.Buffer
	s := NewStdIO(StdIOOptions{
		In:  strings.NewReader(""),
		Out: &out,
	})

	choice, err := s.ConfirmTool(ToolConfirmation{
		ToolName:      "git_checkout_pr",
		AutoPrompt:    "Cloning PR (auto-confirmed):",
		AutoConfirmed: true,
		Details: []ToolConfirmationDetail{
			{Key: "repo", Value: "octocat/Hello-World"},
			{Key: "branch", Value: "pr-42"},
		},
	})
	if err != nil {
		t.Fatalf("ConfirmTool() unexpected error: %v", err)
	}

	if choice != ToolExecutionYes {
		t.Errorf("ConfirmTool() = %v, want %v", choice, ToolExecutionYes)
	}

	output := out.String()
	if !strings.Contains(output, "Cloning PR (auto-confirmed):") {
		t.Errorf("expected AutoPrompt in output, got %q", output)
	}
	if !strings.Contains(output, "repo:   octocat/Hello-World") {
		t.Errorf("expected aligned repo detail in output, got %q", output)
	}
	if !strings.Contains(output, "branch: pr-42") {
		t.Errorf("expected aligned branch detail in output, got %q", output)
	}
}

func TestStdIO_OptionsFiltering(t *testing.T) {
	t.Run("HideThinking and HideGrounding", func(t *testing.T) {
		var out bytes.Buffer
		s := NewStdIO(StdIOOptions{
			Out:           &out,
			HideThinking:  true,
			HideGrounding: true,
		})

		s.Thinking("secret thought")
		s.Grounding(&GroundingMetadata{
			WebSearchQueries: []string{"golang io"},
		})

		if out.Len() != 0 {
			t.Errorf("expected no output when thinking and grounding are hidden, got %q", out.String())
		}
	})

	t.Run("Quiet suppresses routine output but keeps Warn and ConfirmTool", func(t *testing.T) {
		var out, errOut bytes.Buffer
		s := NewStdIO(StdIOOptions{
			In:     strings.NewReader("y\n"),
			Out:    &out,
			ErrOut: &errOut,
			Quiet:  true,
		})

		s.ChatStarted()
		s.Usage(Usage{InputTokens: 10, OutputTokens: 20})
		s.Thinking("thought")
		s.AssistantMessage("reply")
		s.ImageSaved("img.png")
		s.Grounding(&GroundingMetadata{WebSearchQueries: []string{"q"}})
		s.ToolCall("bash", map[string]any{"command": "pwd"})
		s.Compacting(1000, 500, 4, 8)
		s.RouteHandoff("planner", "builder", RouteSelection{Route: "builder", Confidence: 0.9, Reason: "approved"})

		if out.Len() != 0 {
			t.Errorf("expected quiet mode to suppress routine stdout, got %q", out.String())
		}

		s.Warn("something went wrong: %d", 42)
		if !strings.Contains(errOut.String(), "Warning: something went wrong: 42") {
			t.Errorf("expected Warn to write to ErrOut even in quiet mode, got %q", errOut.String())
		}

		choice, err := s.ConfirmTool(ToolConfirmation{
			ToolName: "bash",
			Prompt:   "Confirm command:",
			Details:  []ToolConfirmationDetail{{Value: "rm -rf"}},
		})
		if err != nil || choice != ToolExecutionYes {
			t.Fatalf("expected ConfirmTool to prompt even in quiet mode, got choice=%v err=%v", choice, err)
		}
	})
}
