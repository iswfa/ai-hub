package adapters

// 搭子模型清单 —— 照抄 dumate2api/src/dumate-catalog.default.json（embed 进二进制）。

import (
	_ "embed"
	"encoding/json"
	"sort"
	"sync"
)

//go:embed dumate-catalog.json
var dumateCatalogJSON []byte

var (
	dumateCatalogOnce sync.Once
	dumateCatalogIDs  []string
)

func dumateCatalogModels() []Model {
	dumateCatalogOnce.Do(func() {
		var doc struct {
			Models map[string]struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"models"`
		}
		if json.Unmarshal(dumateCatalogJSON, &doc) != nil {
			dumateCatalogIDs = []string{"dm-auto-model/text.L0"}
			return
		}
		ids := make([]string, 0, len(doc.Models))
		for k := range doc.Models {
			ids = append(ids, k)
		}
		sort.Strings(ids)
		dumateCatalogIDs = ids
	})
	out := make([]Model, 0, len(dumateCatalogIDs))
	for _, id := range dumateCatalogIDs {
		out = append(out, Model{ID: "dumate/" + id, Raw: id, Bridge: "dumate"})
	}
	return out
}
