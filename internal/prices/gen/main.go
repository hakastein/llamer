// gen скачивает справочник LiteLLM и пишет цены чат-моделей в файл из аргумента.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"

	"github.com/hakastein/smith/prices"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("использование: gen <prices.json>")
	}
	data, err := prices.Fetch(context.Background(), http.DefaultClient, prices.LiteLLM)
	if err != nil {
		return err
	}
	catalog, err := prices.Parse(data)
	if err != nil {
		return err
	}
	out, err := json.MarshalIndent(catalog, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(args[0], append(out, '\n'), 0o644)
}
