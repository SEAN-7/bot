package main

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var models = map[string]string{"openai": "gpt-5-mini", "anthropic": "claude-sonnet-4-6"}
var apiKey = regexp.MustCompile(`^sk-[A-Za-z0-9_-]{12,512}$`)

func (q request) valid() bool {
	if q.Provider != "" || q.Key != "" {
		return models[q.Provider] != "" && apiKey.MatchString(q.Key) && q.Message == ""
	}
	return q.Message == "" || len(q.Message) <= 16000 && strings.TrimSpace(q.Message) != ""
}

const control = "/etc/agent/agents/main"
const inbox = "/home/.inbox/agent-1"

func worker(in io.Reader, out io.Writer) error {
	var q request
	if json.NewDecoder(io.LimitReader(in, 128<<10)).Decode(&q) != nil || !q.valid() {
		return errors.New("invalid request")
	}
	result, err := process(q)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}

func process(q request) (state, error) {
	saved, err := os.ReadFile("/etc/agent/cloud-provider")
	if err != nil && !os.IsNotExist(err) {
		return state{}, err
	}
	provider := string(saved)
	if q.Key != "" {
		if provider != "" && provider != q.Provider {
			return state{}, errors.New("provider mismatch")
		}
		if err := configure(q, provider == ""); err != nil {
			return state{}, err
		}
		provider = q.Provider
	}
	if provider == "" {
		return state{Status: "key"}, nil
	}
	if _, err := os.Lstat(control + "/home"); os.IsNotExist(err) {
		return state{Status: "starting"}, nil
	} else if err != nil {
		return state{}, err
	}
	if q.Message != "" {
		name := time.Now().UTC().Format("20060102T150405.000000000Z") + "-" + rand.Text() + ".txt"
		if err := atomicWrite("/home", inbox+"/"+name, []byte(q.Message), 0644); err != nil {
			return state{}, err
		}
	}
	result, err := history("/var/log/agent/main")
	result.Provider = provider
	return result, err
}

func atomicWrite(dir, path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(dir, ".cloud-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func configure(q request, first bool) error {
	env := strings.ToUpper(q.Provider) + "_API_KEY=" + q.Key + "\n"
	if q.Provider == "openai" {
		env += "OPENAI_MODELS=" + models[q.Provider] + "\n"
	} else {
		env += "ANTHROPIC_BASE_URL=https://api.anthropic.com\n"
	}
	dir := "/etc/agent/credentials"
	if err := atomicWrite(dir, dir+"/"+q.Provider+".env", []byte(env), 0600); err != nil {
		return err
	}
	if !first {
		return nil
	}
	cmd := exec.Command("/usr/local/bin/agent", "provider", "install", q.Provider, "/opt/bot/plugin-"+q.Provider)
	if err := cmd.Run(); err != nil {
		return err
	}
	if err := os.MkdirAll(control, 0700); err != nil {
		return err
	}
	config, _ := json.Marshal(map[string]string{"provider": q.Provider, "model": models[q.Provider]})
	if err := atomicWrite(control, control+"/config.json", config, 0600); err != nil {
		return err
	}
	return atomicWrite("/etc/agent", "/etc/agent/cloud-provider", []byte(q.Provider), 0600)
}

// Only show human inputs and final answers. Tool output, reasoning,
// credentials and provider diagnostics never belong in the transcript.
func history(dir string) (state, error) {
	result := state{Status: "ready"}
	paths, err := filepath.Glob(dir + "/*.jsonl")
	if err != nil {
		return state{}, err
	}
	for _, path := range paths[max(0, len(paths)-40):] {
		f, err := os.Open(path)
		if err != nil {
			return state{}, err
		}
		err = readRun(f, &result)
		f.Close()
		if err != nil {
			return state{}, err
		}
	}
	return result, nil
}

func readRun(r io.Reader, s *state) error {
	b := bufio.NewReader(r)
	for {
		line, err := b.ReadBytes('\n')
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		var record struct {
			Type, From, Content, Text, Reason string
			Command                           *string
		}
		if err := json.Unmarshal(line, &record); err != nil {
			return err
		}
		switch record.Type {
		case "start":
			s.Status = "working"
		case "inbox":
			if record.From == "owner" {
				s.Messages = append(s.Messages, message{"you", record.Content})
			}
		case "assistant":
			s.Status = "working"
			if record.Command == nil && record.Text != "" {
				s.Messages = append(s.Messages, message{"bot", record.Text})
			}
		case "provider_error":
			s.Status = "provider_error"
		case "end":
			s.Status = "ready"
			if record.Reason != "done" {
				s.Status = "interrupted"
			}
		}
	}
}
