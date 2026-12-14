// Package prices — снимок справочника LiteLLM; обновляется через `make prices`.
package prices

import (
	_ "embed"
	"encoding/json"
	"sync"

	"github.com/hakastein/smith/prices"
)

//go:embed prices.json
var data []byte

// Catalog возвращает цены моделей из встроенного prices.json; разбирает его один раз и паникует, если он испорчен.
var Catalog = sync.OnceValue(func() prices.Catalog {
	var out prices.Catalog
	if err := json.Unmarshal(data, &out); err != nil {
		panic("prices.json: " + err.Error())
	}
	return out
})
