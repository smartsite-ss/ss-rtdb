// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// `rtdbctl` executable entry point: run one invocation and exit with its code.

package main

import (
	"os"

	"github.com/smartsite-ss/ss-rtdb/rtdb-go/internal/cli"
)

func main() {
	os.Exit(cli.RunCli(os.Args[1:], cli.Options{
		Stdout: os.Stdout,
		Stderr: os.Stderr,
		Stdin:  os.Stdin,
	}))
}
