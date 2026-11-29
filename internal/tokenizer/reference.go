package tokenizer

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"regexp"
)

var sha = regexp.MustCompile(`^[0-9a-f]{40}$`)

type Request struct {
	Prefix     string `json:"prefix"`
	Suffix     string `json:"suffix"`
	Completion string `json:"completion"`
	Budget     int    `json:"budget"`
}

type Window struct {
	Prefix string `json:"prefix"`
	Suffix string `json:"suffix"`
	Tokens int    `json:"tokens"`
}

type Reference struct {
	cmd      *exec.Cmd
	input    io.WriteCloser
	scanner  *bufio.Scanner
	writer   *json.Encoder
	Revision string
}

func Start(ctx context.Context, python, script, revision string) (*Reference, error) {
	if !sha.MatchString(revision) {
		return nil, errors.New("tokenizer revision must be a full commit SHA")
	}
	cmd := exec.CommandContext(ctx, python, script, "--revision", revision)
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		input.Close()
		return nil, err
	}
	scanner := bufio.NewScanner(output)
	scanner.Buffer(make([]byte, 16*1024), 2*1024*1024)
	return &Reference{cmd, input, scanner, json.NewEncoder(input), revision}, nil
}

func (r *Reference) Prepare(item Request) (*Window, error) {
	if err := r.writer.Encode(item); err != nil {
		return nil, err
	}
	if !r.scanner.Scan() {
		if err := r.scanner.Err(); err != nil {
			return nil, err
		}
		return nil, errors.New("reference tokenizer stopped without a response")
	}
	var window *Window
	err := json.Unmarshal(r.scanner.Bytes(), &window)
	return window, err
}

func (r *Reference) Close() error {
	r.input.Close()
	return r.cmd.Wait()
}
