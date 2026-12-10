package main

import (
	"context"
	"fmt"
	"os"

	"github.com/aklkbqx/agy-swap/v3/internal/app"
)

var version = "3.1.0"

func main() {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	application, err := app.NewDemo(version, os.Stdin, os.Stdout, os.Stderr, app.DemoOptions{Home: home})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if len(os.Args) >= 2 && os.Args[1] == "run" {
		os.Exit(application.RunDemoRuntime(context.Background(), os.Args[2:]))
	}
	os.Exit(application.Run(context.Background(), os.Args[1:]))
}
