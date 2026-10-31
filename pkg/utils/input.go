package utils

import (
	"bufio"
	"os"
	"strings"
)

var (
	cachedStdin   *os.File
	cachedScanner *bufio.Scanner
)

func getStdinScanner() *bufio.Scanner {
	if cachedScanner == nil || cachedStdin != os.Stdin {
		cachedStdin = os.Stdin
		cachedScanner = bufio.NewScanner(os.Stdin)
		cachedScanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	}

	return cachedScanner
}

// ReadMultilineInput reads input from stdin until an empty line is entered.
// It returns the combined input joined by newlines.
func ReadMultilineInput() (string, error) {
	scanner := getStdinScanner()
	var lines []string
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			break
		}
		lines = append(lines, line)
	}

	if err := scanner.Err(); err != nil {
		return "", err
	}

	return strings.Join(lines, "\n"), nil
}

// ReadUserInput reads a single line of input from the user with a prompt
func ReadUserInput() (string, error) {
	scanner := getStdinScanner()
	scanner.Scan()
	input := scanner.Text()

	return input, scanner.Err()
}
