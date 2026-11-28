package recommend

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"video-recs/internal/model"
)

func TestNormalizeKeywords(t *testing.T) {
	got, err := NormalizeKeywords(" Sports, cooking ,cooking,bollywood ")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"bollywood", "cooking", "sports"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}

	bad := []string{"", " , ", "a", "has space", "drop;table", "a,b,c,d,e,f", "this-keyword-is-way-too-long-to-be-valid"}
	for _, in := range bad {
		if _, err := NormalizeKeywords(in); err == nil {
			t.Errorf("expected error for %q", in)
		}
	}
}

func TestSplit(t *testing.T) {
	cases := map[int][]int{
		1: {10},
		2: {5, 5},
		3: {4, 3, 3},
		4: {3, 3, 2, 2},
		5: {2, 2, 2, 2, 2},
	}
	for n, want := range cases {
		if got := Split(n, 10); !reflect.DeepEqual(got, want) {
			t.Errorf("Split(%d) = %v, want %v", n, got, want)
		}
	}
}

func fakeList(kw string, n int, shared bool) []model.Video {
	out := make([]model.Video, 0, n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("%s-%d", kw, i)
		if shared && i == 0 {
			id = "shared-0"
		}
		out = append(out, model.Video{
			VideoID:     id,
			ViewCount:   int64(1000 * (n - i)),
			PublishedAt: time.Now().Add(-time.Duration(i) * 24 * time.Hour),
		})
	}
	return out
}

func TestSelectQuotaDedupeAndCount(t *testing.T) {
	lists := map[string][]model.Video{
		"cooking":   fakeList("cooking", 25, true),
		"sports":    fakeList("sports", 25, true),
		"bollywood": fakeList("bollywood", 25, false),
	}
	got := Select(lists, Total)
	if len(got) != 10 {
		t.Fatalf("expected 10 videos, got %d", len(got))
	}
	seen := map[string]bool{}
	for _, v := range got {
		if seen[v.VideoID] {
			t.Fatalf("duplicate video %s", v.VideoID)
		}
		seen[v.VideoID] = true
		if len(v.MatchedKeywords) == 0 {
			t.Fatalf("video %s has no matched keywords", v.VideoID)
		}
	}
	for _, v := range got {
		if v.VideoID == "shared-0" && len(v.MatchedKeywords) != 2 {
			t.Fatalf("shared video should match 2 keywords, got %v", v.MatchedKeywords)
		}
	}
}

func TestSelectRefillWhenKeywordIsShort(t *testing.T) {
	lists := map[string][]model.Video{
		"a1": fakeList("a1", 2, false),
		"b2": fakeList("b2", 25, false),
	}
	got := Select(lists, Total)
	if len(got) != 10 {
		t.Fatalf("expected refill to reach 10, got %d", len(got))
	}
}

func TestSelectEmpty(t *testing.T) {
	if got := Select(map[string][]model.Video{"x1": nil}, Total); got != nil {
		t.Fatalf("expected nil, got %v", got)
	}
}
