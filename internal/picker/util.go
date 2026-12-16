package picker

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
)

// TMDB's film genres, without "TV Movie".
var genreNames = map[int]string{
	28: "Action", 12: "Adventure", 16: "Animation", 35: "Comedy", 80: "Crime", 99: "Documentary",
	18: "Drama", 10751: "Family", 14: "Fantasy", 36: "History", 27: "Horror", 10402: "Music",
	9648: "Mystery", 10749: "Romance", 878: "Science fiction", 53: "Thriller", 10752: "War", 37: "Western",
}

var genreArticle = map[int]string{
	28: "an action film", 12: "an adventure", 16: "animated", 35: "a comedy", 80: "a crime film", 99: "a documentary",
	18: "a drama", 10751: "a family film", 14: "a fantasy", 36: "a historical film", 27: "a horror", 10402: "about music",
	9648: "a mystery", 10749: "a romance", 878: "science fiction", 53: "a thriller", 10752: "a war film", 37: "a western",
}

var languageNames = map[string]string{
	"ko": "Korean", "ja": "Japanese", "fr": "French", "es": "Spanish", "it": "Italian", "de": "German",
	"da": "Danish", "sv": "Swedish", "no": "Norwegian", "pt": "Portuguese", "zh": "Mandarin", "cn": "Cantonese",
	"hi": "Hindi", "fa": "Persian", "pl": "Polish",
}

func clamp(v, lo, hi float64) float64 { return min(hi, max(lo, v)) }

func sortedKeys[K cmp.Ordered, V any](m map[K]V) []K { return slices.Sorted(maps.Keys(m)) }

func topKeys(m map[int]float64, n int) []int {
	keys := sortedKeys(m)
	slices.SortStableFunc(keys, func(a, b int) int { return cmp.Compare(m[b], m[a]) })
	return keys[:min(n, len(keys))]
}

func join(names []string) string {
	if len(names) == 2 {
		return names[0] + " and " + names[1]
	}
	return names[0]
}

func thousands(n int) string {
	if n < 1000 {
		return fmt.Sprint(n)
	}
	return fmt.Sprintf("%d,%03d", n/1000, n%1000)
}

// each runs fn for 0..n-1 at once. The Seerr client limits the real concurrency.
func each(n int, fn func(int) error) error {
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { errs[i] = fn(i) })
	}
	wg.Wait()
	return errors.Join(errs...)
}
