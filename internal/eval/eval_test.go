package eval

import "testing"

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
