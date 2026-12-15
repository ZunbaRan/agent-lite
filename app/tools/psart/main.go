package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, "usage: psart <palette|process> [flags]\n")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "palette":
		err = runPalette(os.Args[2:])
	case "process":
		err = runProcess(os.Args[2:])
	default:
		err = fmt.Errorf("unknown subcommand %q (expected palette or process)", os.Args[1])
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "psart %s error: %v\n", os.Args[1], err)
		os.Exit(1)
	}
}
