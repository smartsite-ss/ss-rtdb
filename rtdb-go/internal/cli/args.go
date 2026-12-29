// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Argument parsing of `rtdbctl` (spec/cli/commands.md §1): the first non-option word is the
// subcommand, later non-option words are positionals, `--key value` and `--key=value` are
// equivalent, and boolean switches only accept the bare `--key` form.

package cli

import (
	"fmt"
	"strings"
)

// UsageError is a bad invocation (unknown command, missing positional, malformed value): exit code 2.
type UsageError struct {
	Message string
}

func (e *UsageError) Error() string { return e.Message }

func usageError(format string, args ...any) *UsageError {
	return &UsageError{Message: fmt.Sprintf(format, args...)}
}

// ParsedArgs is the result of one command line.
type ParsedArgs struct {
	Command     string
	Positionals []string
	Options     map[string]string
}

// Global option names that take a value; everything else is treated as a switch.
var valueOptions = map[string]bool{
	"config": true, "data-dir": true, "url": true, "token": true, "timeout": true,
	"prefix": true, "from": true, "to": true, "archive": true,
	"password": true, "role": true, "label": true, "ttl": true,
	"target-points": true, "format-version": true,
}

// ParseArgv parses a raw argument slice.
func ParseArgv(argv []string) (*ParsedArgs, error) {
	parsed := &ParsedArgs{Options: map[string]string{}}
	for index := 0; index < len(argv); index++ {
		argument := argv[index]
		if !strings.HasPrefix(argument, "-") || argument == "-" {
			if parsed.Command == "" {
				parsed.Command = argument
			} else {
				parsed.Positionals = append(parsed.Positionals, argument)
			}
			continue
		}
		name := strings.TrimLeft(argument, "-")
		value := ""
		hasValue := false
		if before, after, found := strings.Cut(name, "="); found {
			name, value, hasValue = before, after, true
		}
		if _, isSwitch := map[string]bool{"h": true, "help": true, "v": true, "version": true, "json": true, "by-day": true, "disabled": true, "recover-wal": true, "remove": true, "expire": true, "apply": true}[name]; isSwitch && !hasValue {
			parsed.Options[name] = "true"
			continue
		}
		if !valueOptions[name] {
			return nil, usageError("unknown option: %s", argument)
		}
		if !hasValue {
			if index+1 >= len(argv) {
				return nil, usageError("option %s requires a value", argument)
			}
			index++
			value = argv[index]
		}
		parsed.Options[name] = value
	}
	return parsed, nil
}

// FlagString returns an option value or "" when absent.
func (p *ParsedArgs) FlagString(name string) string { return p.Options[name] }

// FlagBool reports a boolean switch (only the bare `--key` form sets it).
func (p *ParsedArgs) FlagBool(name string) bool { return p.Options[name] == "true" }

// RequirePositional returns the positional at the index or a usage error.
func (p *ParsedArgs) RequirePositional(index int, label string) (string, error) {
	if index >= len(p.Positionals) || p.Positionals[index] == "" {
		return "", usageError("missing required argument: <%s>", label)
	}
	return p.Positionals[index], nil
}

// UsageText is the `rtdbctl --help` body.
const UsageText = `rtdbctl - ss-rtdb command line tool (contract v1.0)

Usage:
  rtdbctl <command> [arguments] [options]

Global options:
  --config <path>    Config file (overrides RTDB_CONFIG and ./conf/rtdb-server.json)
  --data-dir <path>  Data root for offline commands (env RTDB_DATA_DIR)
  --url <baseUrl>    Server base URL for remote commands (env RTDB_URL; default http://127.0.0.1:<port>)
  --token <token>    Access token (env RTDB_TOKEN)
  --timeout <ms>     Per-request timeout for remote commands
  --json             Machine-readable JSON output (2-space indent)
  -h, --help         Print usage and exit 0
  -v, --version      Print "rtdbctl <version>" and exit 0

Commands:
  serve                       Run the server in this process (foreground)
  status [--json]             GET /api/v1/status
  metrics <db> [--prefix <p>] GET /api/v1/metrics/{db}, filtered client-side
  backup <db> <dir> [--from <yyyyMMdd>] [--to <yyyyMMdd>]
                              POST /api/v1/backup/{db}
  retention <db> [days]       Read offline; write via PUT /api/v1/retention/{db}
  size <db> [--by-day]        Offline: measure the data root
  diagnose [<db>]             Offline read-only: block-level storage diagnostics (no lock needed)
  repair <db> [<date>] [--recover-wal]
                              Offline: recovery pass; --recover-wal salvages embedded WAL records
  alias <db> [<old> <new>] [--remove]
                              Offline: list, set or remove metric aliases (read-time redirect)
  compact <db> [<date>] [--expire]
                              Offline: rewrite day segments dropping expired metric blocks
  reblock <db> [<date>] [--apply] [--target-points <n>] [--format-version <1|2>]
                              Offline: re-split and re-encode day blocks at the target block size
  restore <db> <dir>          Offline: replace/merge from a backup directory
  restore <db> --archive <yyyyMMdd>
                              Offline: restore one archived day
  archive <db> [<yyyyMMdd>]   Offline: list archives or pack one day
  metadata rebuild <db> [--from <yyyyMMdd>] [--to <yyyyMMdd>]
                              Offline: rebuild derived day/database metric metadata
  user add <name> --password <pw> [--role <role>] [--disabled]
  user list | user remove <name> | user passwd <name> --password <pw>
  token issue <user> [--role <role>] [--label <text>] [--ttl <ms>]
  token list | token revoke <tokenId>

Exit codes: 0 success, 1 runtime failure, 2 usage error.
Offline commands (size/repair/restore/archive/metadata rebuild/retention read) require the server to
be stopped: they fail with E_DB_LOCKED while a running instance holds the data root lock.
`
