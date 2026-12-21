package main

import (
	"os"

	"github.com/johannSo/Peek/internal/cli/cmd"
)

func main() {
	os.Exit(cmd.Execute())
}
