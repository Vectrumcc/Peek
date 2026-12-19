package main

import (
	"os"

	"github.com/johannSo/ai-head/internal/cli/cmd"
)

func main() {
	os.Exit(cmd.Execute())
}
