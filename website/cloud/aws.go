package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

func ec2(ctx context.Context, action string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "aws", append([]string{"ec2", action, "--output", "text", "--no-cli-pager"}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("EC2 %s: %w", action, err)
	}
	return strings.TrimSpace(string(out)), nil
}

var instanceID = regexp.MustCompile(`^i-[0-9a-f]{8,17}$`)

// Persist the intent before launch. Retrying RunInstances with the same
// client token recovers a lost response without assigning a second machine.
func (s *server) instance(ctx context.Context, user string, create bool) (string, error) {
	path := s.dir + "/" + user
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		if !create {
			return "", nil
		}
		if err = os.WriteFile(path, nil, 0600); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	id := string(data)
	if id == "" {
		id, err = ec2(ctx, "run-instances", "--launch-template", "LaunchTemplateId="+s.template, "--client-token", s.template+"-"+user, "--query", "Instances[0].InstanceId")
		if err != nil {
			return "", err
		}
		if !instanceID.MatchString(id) {
			return "", errors.New("invalid instance id")
		}
		if err = os.WriteFile(path+".new", []byte(id), 0600); err != nil {
			return "", err
		}
		if err = os.Rename(path+".new", path); err != nil {
			return "", err
		}
	}
	if !instanceID.MatchString(id) {
		return "", errors.New("invalid binding")
	}
	return id, nil
}

func (s *server) handle(ctx context.Context, user string, q *request) (state, error) {
	lock, _ := s.locks.LoadOrStore(user, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	if !mu.TryLock() {
		return state{}, errors.New("account busy")
	}
	defer mu.Unlock()
	paid, err := s.paid(ctx, user)
	if err != nil {
		return state{}, fmt.Errorf("billing: %w", err)
	}
	plan := state{Status: "subscribe"}
	if !paid && q != nil {
		return plan, nil
	}
	if paid && q == nil {
		return state{}, nil
	}
	id, err := s.instance(ctx, user, paid)
	if err != nil || id == "" {
		return plan, err
	}
	status, err := ec2(ctx, "describe-instances", "--instance-ids", id, "--query", "Reservations[0].Instances[0].State.Name")
	if err != nil {
		return state{}, err
	}
	if !paid {
		if status == "running" {
			_, err = ec2(ctx, "stop-instances", "--instance-ids", id)
		}
		return plan, err
	}
	starting := state{Status: "starting"}
	switch status {
	case "stopped":
		_, err = ec2(ctx, "start-instances", "--instance-ids", id)
		return starting, err
	case "pending", "stopping":
		return starting, nil
	case "running":
	default:
		return state{}, errors.New("unexpected instance state")
	}
	// Only fixed arguments and a validated instance ID reach SSH. User
	// content, including credentials, travels over stdin.
	cmd := exec.CommandContext(ctx, "ssh", "-T", "-oBatchMode=yes", "-oConnectTimeout=12", "-oStrictHostKeyChecking=accept-new",
		"-oUserKnownHostsFile="+s.dir+"/known_hosts",
		"-oProxyCommand=aws ssm start-session --target %h --document-name AWS-StartSSHSession --parameters portNumber=%p", "root@"+id, "worker")
	input, _ := json.Marshal(q)
	cmd.Stdin = bytes.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 255 && *q == (request{}) {
			return starting, nil
		}
		return state{}, errors.New("bot connection failed")
	}
	var result state
	err = json.Unmarshal(out, &result)
	return result, err
}

// Recheck even after the browser closes. A Clerk outage denies API access
// but leaves machines intact until the subscription can be checked.
func (s *server) reconcile() {
	for {
		entries, err := os.ReadDir(s.dir)
		if err != nil {
			log.Print(err)
		}
		for _, entry := range entries {
			if !userID.MatchString(entry.Name()) {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			_, err := s.handle(ctx, entry.Name(), nil)
			cancel()
			if err != nil {
				log.Print(err)
			}
		}
		time.Sleep(5 * time.Minute)
	}
}
