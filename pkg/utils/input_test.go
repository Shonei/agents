package utils

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestReadMultilineInput(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "Single line",
			input:    "Hello\n\n",
			expected: "Hello",
		},
		{
			name:     "Multiple lines",
			input:    "Line 1\nLine 2\n\n",
			expected: "Line 1\nLine 2",
		},
		{
			name:     "Empty input",
			input:    "\n",
			expected: "",
		},
		{
			name:     "Lines with spaces",
			input:    "  Line 1  \n  Line 2  \n\n",
			expected: "  Line 1  \n  Line 2  ",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create a pipe to mock Stdin
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatalf("Failed to create pipe: %v", err)
			}

			// Save original Stdin and restore it after test
			oldStdin := os.Stdin
			defer func() { os.Stdin = oldStdin }()
			os.Stdin = r

			// Write input to pipe in a goroutine
			go func() {
				defer w.Close()
				_, err := io.WriteString(w, tt.input)
				if err != nil {
					t.Errorf("Failed to write to pipe: %v", err)
				}
			}()

			// Call function
			got, err := ReadMultilineInput()
			if err != nil {
				t.Errorf("ReadMultilineInput() error = %v", err)

				return
			}

			if got != tt.expected {
				t.Errorf("ReadMultilineInput() = %q, want %q", got, tt.expected)
			}
		})
	}
}

func TestGatherUserContent_MultiLinePastedInput(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("Failed to create pipe: %v", err)
	}

	oldStdin := os.Stdin
	defer func() { os.Stdin = oldStdin }()
	os.Stdin = r

	go func() {
		defer w.Close()
		_, _ = io.WriteString(w, "First line\nSecond line\nThird line\n\n")
	}()

	got, err := GatherUserContent()
	if err != nil {
		t.Fatalf("GatherUserContent() error = %v", err)
	}

	want := "First line\nSecond line\nThird line\n"
	if got != want {
		t.Errorf("GatherUserContent() = %q, want %q", got, want)
	}
}

func TestAskUserConfirmation(t *testing.T) {
	testCases := []struct {
		input    string
		expected ToolExecutionChoice
	}{
		{"y\n", ToolExecutionYes},
		{"YES\n", ToolExecutionYes},
		{"s\n", ToolExecutionSkip},
		{"SKIP\n", ToolExecutionSkip},
		{"a\n", ToolExecutionAbort},
		{"ABORT\n", ToolExecutionAbort},
		{"other\n", ToolExecutionUnknown},
	}

	for _, tc := range testCases {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("Failed to create pipe: %v", err)
		}

		oldStdin := os.Stdin
		os.Stdin = r

		_, _ = io.WriteString(w, tc.input)
		_ = w.Close()

		got, err := AskUserConfirmation()
		os.Stdin = oldStdin
		_ = r.Close()

		if err != nil {
			t.Fatalf("AskUserConfirmation(%q) unexpected error: %v", tc.input, err)
		}

		if got != tc.expected {
			t.Errorf("AskUserConfirmation(%q) = %v, want %v", strings.TrimSpace(tc.input), got, tc.expected)
		}
	}
}
