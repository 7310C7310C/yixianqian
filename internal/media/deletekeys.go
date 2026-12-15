package media

// deleteVariantWidths mirrors the httpserver deletion list: 1280 is no longer
// generated but old deployments still have those objects in R2.
var deleteVariantWidths = []int{768, 1024, 1280}

// MediaDeleteKeys returns every object key owned by one media row: the
// original, the 512 thumb, the JPEG width variants and their WebP derivatives.
// Empty keys are skipped and duplicates are collapsed, so callers can remove
// the result without worrying about shared or missing keys.
func MediaDeleteKeys(objectKey, thumbKey string) []string {
	keys := make([]string, 0, 10)
	seen := make(map[string]struct{}, 10)
	add := func(key string) {
		if key == "" {
			return
		}
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		keys = append(keys, key)
	}

	add(objectKey)
	add(thumbKey)
	for _, width := range deleteVariantWidths {
		add(ThumbVariantKey(thumbKey, width))
	}
	add(WebPBaseKey(thumbKey))
	add(WebPHeroKey(thumbKey))
	for _, width := range deleteVariantWidths {
		add(WebPVariantKey(thumbKey, width))
	}
	return keys
}
