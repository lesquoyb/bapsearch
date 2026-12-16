package extract

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestExtractorsKeepStructureAndDropBoilerplate(t *testing.T) {
	body, err := os.ReadFile("testdata/recipe.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range Names() {
		t.Run(name, func(t *testing.T) {
			extractor, err := ByName(name)
			if err != nil {
				t.Fatal(err)
			}
			doc, err := extractor.Extract("https://example.com/carottes-vichy", body)
			if err != nil {
				t.Fatal(err)
			}
			text := doc.Text()
			for _, want := range []string{
				"## Ingrédients",
				"- 1 kg de carottes",
				"  - ou de miel",
				"2. Les cuire vingt minutes",
				"Portions | Temps total",
				"Servir chaud, parsemé de persil frais haché.\nBon appétit !",
			} {
				if !strings.Contains(text, want) {
					t.Errorf("missing %q in:\n%s", want, text)
				}
			}
			for _, boilerplate := range []string{"Mentions légales", "Toutes nos recettes", "Nous utilisons des cookies"} {
				if strings.Contains(text, boilerplate) {
					t.Errorf("boilerplate %q kept:\n%s", boilerplate, text)
				}
			}
			if !strings.Contains(doc.Title, "Carottes Vichy") || doc.Extractor != name {
				t.Errorf("title %q extractor %q", doc.Title, doc.Extractor)
			}
		})
	}
}

func TestEmptyShellHasNoContent(t *testing.T) {
	shell := []byte(`<html><head><title>App</title></head><body><div id="root"></div><script>render()</script></body></html>`)
	for _, name := range Names() {
		extractor, _ := ByName(name)
		if _, err := extractor.Extract("https://example.com/app", shell); !errors.Is(err, ErrNoContent) {
			t.Errorf("%s: want ErrNoContent, got %v", name, err)
		}
	}
}

func TestBlocksFromLooseText(t *testing.T) {
	doc, err := (readabilityExtractor{}).Extract("https://example.com/", []byte(`<html><body><article><div>Une phrase posée directement dans un bloc, sans paragraphe, mais assez longue pour être retenue comme contenu principal de la page par l'extracteur. <a href="/x">Un lien</a> suit.</div><pre>  indenté
  conservé</pre></article></body></html>`))
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Blocks) != 2 || doc.Blocks[0].Kind != Paragraph || doc.Blocks[1].Kind != Code {
		t.Fatalf("blocks = %+v", doc.Blocks)
	}
	if !strings.HasSuffix(doc.Blocks[0].Text, "Un lien suit.") || !strings.HasSuffix(doc.Blocks[1].Text, "indenté\n  conservé") {
		t.Fatalf("blocks = %+v", doc.Blocks)
	}
}

func TestAbsoluteImage(t *testing.T) {
	for image, want := range map[string]string{
		"/img/a.jpg":                 "https://example.org/img/a.jpg",
		"b.png":                      "https://example.org/dir/b.png",
		"//cdn.example.net/c.webp":   "https://cdn.example.net/c.webp",
		"http://other.example/d.jpg": "http://other.example/d.jpg",
		"javascript:alert(1)":        "",
		"data:image/png;base64,AAAA": "",
		"  ":                         "",
	} {
		if got := absoluteImage("https://example.org/dir/page.html", image); got != want {
			t.Errorf("%q → %q, want %q", image, got, want)
		}
	}
}
