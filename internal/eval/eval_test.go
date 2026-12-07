package eval

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lesquoyb/bapsearch/internal/search"
)

func TestRepositoryEvalSetIsValid(t *testing.T) {
	questions, err := Load("../../eval/questions.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if len(questions) < 30 {
		t.Fatalf("only %d questions", len(questions))
	}
	langs := map[string]int{}
	kinds := map[string]int{}
	for _, q := range questions {
		langs[q.Lang]++
		kinds[q.Kind]++
	}
	if langs["fr"] == 0 || langs["en"] == 0 {
		t.Fatalf("languages = %v", langs)
	}
	for kind := range Kinds {
		if kinds[kind] == 0 {
			t.Errorf("no question of kind %q", kind)
		}
	}
}

func TestMatches(t *testing.T) {
	q := Question{ExpectAll: []string{"farine", "lait"}, ExpectAny: []string{"œuf", "oeuf"}}
	if !q.Matches("Mélangez la Farine, les oeufs et le LAIT.") {
		t.Fatal("should match")
	}
	if q.Matches("Mélangez la farine et les œufs.") {
		t.Fatal("lait is required")
	}
	if !(Question{ExpectAll: []string{"page", "brin"}}).Matches("Larry Page and Sergey Brin") {
		t.Fatal("expect_all alone should match")
	}
}

func TestStageRefinesHeadOnly(t *testing.T) {
	cheap := []int{2, 0, 1, 3}
	scores := []float64{0.9, 0.1, 0.2, 0.8}
	costs := []time.Duration{time.Second, time.Second, time.Second, time.Second}
	order, took := stage(cheap, scores, costs, 2)
	if want := []int{0, 2, 1, 3}; !reflect.DeepEqual(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	if took != 2*time.Second {
		t.Fatalf("took = %v, want the two head passages", took)
	}
	if order, _ := stage(cheap, scores, costs, 10); !reflect.DeepEqual(order, []int{0, 3, 2, 1}) {
		t.Fatalf("head larger than the list: order = %v", order)
	}
}

func TestFuseLists(t *testing.T) {
	r := func(urls ...string) []search.Result {
		var out []search.Result
		for _, u := range urls {
			out = append(out, search.Result{URL: u})
		}
		return out
	}
	got := top(fuseLists([][]search.Result{r("https://a/", "https://b/", "https://c/"), r("https://c/", "https://d/")}), 10)
	want := []string{"https://c/", "https://a/", "https://b/", "https://d/"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("fused %v, want %v (c is in both lists, then the first list's order)", got, want)
	}
	if got := top(fuseLists(nil), 3); len(got) != 0 {
		t.Fatalf("no list: %v", got)
	}
}
