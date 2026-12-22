// llamer — агентное ревью изменений: оценка, разбирающие этапы, дедупликация, скептик.
package main

import (
	"os"

	"github.com/hakastein/llamer/internal/cli"
	_ "github.com/hakastein/smith/drivers/antigravity"
	_ "github.com/hakastein/smith/drivers/claude"
	_ "github.com/hakastein/smith/drivers/codex"
)

func main() {
	os.Exit(cli.Execute(os.Args[1:], os.Stdout))
}
