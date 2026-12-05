// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// `rtdbctl` entry orchestration: resolve configuration (defaults -> config file -> environment ->
// explicit flags), build the environment, dispatch one subcommand and map failures to exit codes
// (0 success / 1 runtime failure / 2 usage failure), mirroring rtdb-node/packages/cli/src/cli.ts.

package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/smartsite-ss/ss-rtdb/rtdb-go/client"
	rtdberrors "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/errors"
	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbserver/config"
)

// CLIVersion is the `rtdbctl --version` string.
const CLIVersion = "0.1.0"

// Options configure one RunCli invocation (tests inject IO and the environment).
type Options struct {
	Stdout io.Writer
	Stderr io.Writer
	Env    func(string) string
	Stdin  io.Reader
}

// RunCli runs one invocation and returns the process exit code. It never panics for user-level
// failures: usage problems map to 2, configuration/transport/engine failures map to 1.
func RunCli(argv []string, options Options) int {
	stdout := options.Stdout
	stderr := options.Stderr
	getenv := options.Env
	if getenv == nil {
		getenv = os.Getenv
	}
	out := func(line string) { _, _ = io.WriteString(stdout, line+"\n") }
	errOut := func(line string) { _, _ = io.WriteString(stderr, line+"\n") }

	parsed, parseErr := ParseArgv(argv)
	if parseErr != nil {
		errOut(parseErr.Error())
		errOut("Run \"rtdbctl --help\" for usage.")
		return 2
	}
	if parsed.FlagBool("version") {
		out(fmt.Sprintf("rtdbctl %s", CLIVersion))
		return 0
	}
	if parsed.Command == "" || parsed.Command == "help" || parsed.FlagBool("help") {
		out(UsageText)
		return 0
	}
	handler, known := Handlers[parsed.Command]
	if !known {
		errOut(fmt.Sprintf("unknown command: %s", parsed.Command))
		errOut(UsageText)
		return 2
	}

	configFilePath := parsed.FlagString("config")
	cfg, _, configErr := config.Load(configFilePath)
	if configErr != nil {
		reportError(errOut, configErr)
		return 1
	}
	timeout := 0
	if value := parsed.FlagString("timeout"); value != "" {
		parsedTimeout, err := strconv.Atoi(value)
		if err != nil || parsedTimeout <= 0 {
			errOut(fmt.Sprintf("timeout must be a positive integer of milliseconds: %s", value))
			errOut("Run \"rtdbctl --help\" for usage.")
			return 2
		}
		timeout = parsedTimeout
	}
	dataDir := parsed.FlagString("data-dir")
	if dataDir == "" {
		dataDir = cfg.DataDir
	}
	baseURL := parsed.FlagString("url")
	if baseURL == "" {
		baseURL = getenv("RTDB_URL")
	}
	if baseURL == "" {
		baseURL = fmt.Sprintf("http://127.0.0.1:%d", cfg.Port)
	}
	token := parsed.FlagString("token")
	if token == "" {
		token = getenv("RTDB_TOKEN")
	}
	if token == "" && cfg.AuthEnabled && cfg.AuthMode != "basic" {
		token = cfg.AuthToken
	}

	environment := &Environment{
		Args:    parsed,
		Out:     out,
		Err:     errOut,
		JSON:    parsed.FlagBool("json"),
		Config:  cfg,
		DataDir: dataDir,
		BaseURL: baseURL,
		Token:   token,
		Timeout: timeout,
		Stdin:   options.Stdin,
	}

	code, runErr := handler(environment)
	if runErr != nil {
		if usage, ok := runErr.(*UsageError); ok {
			errOut(usage.Message)
			errOut("Run \"rtdbctl --help\" for usage.")
			return 2
		}
		reportError(errOut, runErr)
		return 1
	}
	return code
}

// reportError renders one runtime failure (spec/cli/commands.md §7): client errors carry their HTTP
// status, engine errors carry the bare code, details append one JSON line when present.
func reportError(errOut func(string), cause error) {
	if clientErr, ok := cause.(*client.ClientError); ok {
		if clientErr.Status > 0 {
			errOut(fmt.Sprintf("[%s] HTTP %d %s", clientErr.Code, clientErr.Status, clientErr.Message))
		} else {
			errOut(fmt.Sprintf("[%s] %s", clientErr.Code, clientErr.Message))
		}
		if len(clientErr.Details) > 0 {
			errOut(fmt.Sprintf("details: %s", renderJSON(clientErr.Details)))
		}
		return
	}
	if code, ok := rtdberrors.CodeOf(cause); ok {
		errOut(fmt.Sprintf("[%s] %s", code, strings.TrimSpace(cause.Error())))
		return
	}
	errOut(cause.Error())
}

// renderJSON renders one value as compact JSON (detail lines keep the server-side shape).
func renderJSON(value any) string {
	rendered, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	return string(rendered)
}
