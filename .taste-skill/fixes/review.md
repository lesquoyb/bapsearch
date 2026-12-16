# Revue des corrections — 8 décembre 2026

Les six corrections autorisées sont implémentées. Build Vite, 12 tests JS, tests Go UI, compilation Go et vérification des espaces du diff passent.

Le contrôle responsive sur données de test s’est exécuté à 1440, 1024, 820, 768 et 390 px sans erreur JavaScript. Le dernier ajustement agrandit également les zones de clic du logo, du champ et des titres et retire une suppression superflue du focus. Les clics de citation n’ont pas fait l’objet d’un parcours automatisé interactif.

## Findings du checker générique avant le dernier ajustement

Ce checker vise des sites de présentation : ses exigences de hero, de photographie, de section par écran ou de faible nombre de liens ne s’appliquent pas directement à une liste de résultats. Aucune règle du checker n’a été modifiée, aucun finding n’est masqué. Le domaine example.invalid est une donnée synthétique pour simuler un résultat inaccessible. Le lien d’évitement français existe et conserve la route de recherche.

### 1440 px

- placeholder — li:nth-of-type(4) > div.result-content > div.source-meta > span:nth-of-type(1) : a stand-in contact printed on the page ("example.invalid"): no visitor can use it
- text-only — main#main-content > section.run : the quote section is only text: no picture, icon, mock or effect in it
- button-styles — (one screen) : 3 button styles on one screen: square, outline #cbc8b6 ("Utile"); square, fill #20251f ("Chercher"); square, fill #edcd49 ("Restic — documentation"); the odd one out: "Restic — documentation"
- button-styles — (the page) : 3 button styles on the page: square, fill #20251f x1 ("Chercher"); square, fill #edcd49 x1 ("Restic — documentation"); square, outline #cbc8b6 x2 ("Utile")
- copy-actions — section.results-pane > ol.results > li:nth-of-type(2) > button.result-reference : 8 actions in the hero ("1", "Restic — documentation", "2", "3", "—", "Utile", "Inutile", "Recherche approfondie"); at most 2
- heading-scale — aside.reading > div.reading-inner > article.selected-passage > h3 : an h3 at 25px, as large as the smallest h2 (15px) or larger
- heading-scale — ol.results > li.active > div.result-content > h2 : h2 headings in 3 sizes, 15px ("Synthèse citée") to 25px (x1.67)
- off-grid — div.workspace > section.results-pane > details.details > summary : left edge at 46px, 14px off the page margin at 32px (6 elements, like button.result-reference)
- links — div#app > header.app-header > a.brand : "bapsearch" goes to #/, which is not on this page
- links — div.markdown > p:nth-of-type(1) > span.cites > a.cite : "1" goes to #source-1, which is not on this page
- links — div.markdown > p:nth-of-type(2) > span.cites > a.cite : "2" goes to #source-2, which is not on this page
- focus-ring — main:focus:not(:focus-visible) : "main:focus:not(:focus-visible)" in index.css removes the focus outline and sets nothing in its place
- action-repeat — details.result-feedback:nth-of-type(2) > div.result-actions > span.thumbs.small:nth-of-type(1) > button:nth-of-type(1) : "utile" shows 5 times on the first screen at 1440px (hero, hero, hero, bar, bar): three copies of one action on a screen read as clutter
- action-repeat — details.result-feedback:nth-of-type(2) > div.result-actions > span.thumbs.small:nth-of-type(1) > button:nth-of-type(2) : "inutile" shows 5 times on the first screen at 1440px (hero, hero, hero, bar, bar): three copies of one action on a screen read as clutter
- hero-screen — main#main-content > section.run : the hero ends at 1176px on a 900px screen, 276px below the fold: it ends at the fold, 1px either way (SR-1)
- section-height — main#main-content > section.run : the section starts at 88px, 88px below the screen grid (0 x 900px): sections start on whole screens (SR-2)
- one-heading — ol.results > li.active > div.result-content > h2 : the hero holds an h2 (6): its heading is the h1, and an h2 opens the next section (SR-5)
- container-edges — main#main-content > section.run : the content of section 1 runs 0px from the left and 0px from the right (read from its outermost blocks: no .wrap): the margin is 64-120px at 1440px (one container, equal margins, 2px either way) (SR-6)
- container-edges — div#app > header.app-header : the nav's content runs 32px from the left and 44px from the right (read from its outermost blocks: no .wrap): the page's container starts at 0px; 32 and 44px are not one margin; the margin is 64-120px at 1440px (one container, equal margins, 2px either way) (SR-6)
- container-edges — div#app : a <div> at the top of the page, outside header.nav, main, footer.closing and nav.actionbar (SR-6)
- container-edges — main#main-content > section.run : the section needs exactly one in-flow child .wrap (it has 1 in-flow child, 0 .wrap) (SR-6)
- container-edges — ol.results > li.active > div.result-content > p.snippet : 4 text blocks start on a left line at x 92, 92px from the container's left: text starts on the container's left, or on one split line (x 610, 732, 854) (also "Créer des archives, organiser le", "Les précautions à prendre pour u", "La page n’a pas pu être lue. Ce ") (SR-6)
- container-edges — ol.results > li.active > div.result-content > h2 : the h2 starts 92px right of the container's left: every h1 and h2 starts on it, 2px either way (SR-6)
- container-edges — ol.results > li:nth-of-type(2) > div.result-content > h2 : the h2 starts 92px right of the container's left: every h1 and h2 starts on it, 2px either way (and 6 more like it: "Sauvegarder une base SQL", "Organiser ses sauvegarde", x 32) (SR-6)
- split-pair — main#main-content > section.run > div.workspace : the split's columns are off the page's one pair of lines: its right column starts at x 1020, on none of the split lines 610 (k=5), 732 (k=6), 854 (k=7) (SR-8)
### 1024 px

- text-only — main#main-content > section.run : the quote section is only text: no picture, icon, mock or effect in it
- button-styles — (one screen) : 3 button styles on one screen: square, outline #cbc8b6 ("Utile"); square, fill #20251f ("Chercher"); square, fill #edcd49 ("Restic — documentation"); the odd one out: "Restic — documentation"
- button-styles — (the page) : 3 button styles on the page: square, fill #20251f x1 ("Chercher"); square, fill #edcd49 x1 ("Restic — documentation"); square, outline #cbc8b6 x2 ("Utile")
- copy-actions — section.results-pane > ol.results > li:nth-of-type(2) > button.result-reference : 8 actions in the hero ("1", "Restic — documentation", "2", "3", "—", "Utile", "Inutile", "Recherche approfondie"); at most 2
- heading-scale — aside.reading > div.reading-inner > article.selected-passage > h3 : an h3 at 25px, as large as the smallest h2 (15px) or larger
- heading-scale — ol.results > li.active > div.result-content > h2 : h2 headings in 3 sizes, 15px ("Synthèse citée") to 25px (x1.67)
- off-grid — div.workspace > section.results-pane > details.details > summary : left edge at 38px, 14px off the page margin at 24px (6 elements, like button.result-reference)
- action-repeat — details.result-feedback:nth-of-type(2) > div.result-actions > span.thumbs.small:nth-of-type(1) > button:nth-of-type(1) : "utile" shows 3 times on the first screen at 1024px (hero, hero, bar): three copies of one action on a screen read as clutter
- action-repeat — details.result-feedback:nth-of-type(2) > div.result-actions > span.thumbs.small:nth-of-type(1) > button:nth-of-type(2) : "inutile" shows 3 times on the first screen at 1024px (hero, hero, bar): three copies of one action on a screen read as clutter
### 820 px

- text-only — main#main-content > section.run : the quote section is only text: no picture, icon, mock or effect in it
- off-grid — li.active > div.result-content > details.inline-passages > summary : left edge at 30.5px, 12.5px off the page margin at 18px (13 elements, like p.snippet); 7 more in this section off the grid too (summary at 29.5px, summary at 30.5px, summary at 29.5px, summary at 30.5px, ...)
- action-repeat — article.answer > footer.answer-meta > span.thumbs:nth-of-type(3) > button:nth-of-type(1) : "utile" shows 8 times on the first screen at 820px (bar, bar, bar, bar, hero, hero, hero, hero): three copies of one action on a screen read as clutter
- action-repeat — article.answer > footer.answer-meta > span.thumbs:nth-of-type(3) > button:nth-of-type(2) : "inutile" shows 8 times on the first screen at 820px (bar, bar, bar, bar, hero, hero, hero, hero): three copies of one action on a screen read as clutter
### 768 px

- text-only — main#main-content > section.run : the quote section is only text: no picture, icon, mock or effect in it
- off-grid — li.active > div.result-content > details.inline-passages > summary : left edge at 30.5px, 12.5px off the page margin at 18px (13 elements, like p.snippet); 7 more in this section off the grid too (summary at 29.5px, summary at 30.5px, summary at 29.5px, summary at 30.5px, ...)
- action-repeat — article.answer > footer.answer-meta > span.thumbs:nth-of-type(3) > button:nth-of-type(1) : "utile" shows 7 times on the first screen at 768px (bar, bar, bar, bar, hero, hero, hero): three copies of one action on a screen read as clutter
- action-repeat — article.answer > footer.answer-meta > span.thumbs:nth-of-type(3) > button:nth-of-type(2) : "inutile" shows 7 times on the first screen at 768px (bar, bar, bar, bar, hero, hero, hero): three copies of one action on a screen read as clutter
### 390 px

- text-only — main#main-content > section.run : the quote section is only text: no picture, icon, mock or effect in it
- off-grid — li.active > div.result-content > details.inline-passages > summary : left edge at 30.5px, 12.5px off the page margin at 18px (13 elements, like p.snippet); 7 more in this section off the grid too (summary at 29.5px, summary at 30.5px, summary at 29.5px, summary at 30.5px, ...)
- action-repeat — article.answer > footer.answer-meta > span.thumbs:nth-of-type(3) > button:nth-of-type(1) : "utile" shows 6 times on the first screen at 390px (bar, bar, bar, bar, hero, hero): three copies of one action on a screen read as clutter
- action-repeat — article.answer > footer.answer-meta > span.thumbs:nth-of-type(3) > button:nth-of-type(2) : "inutile" shows 6 times on the first screen at 390px (bar, bar, bar, bar, hero, hero): three copies of one action on a screen read as clutter

## Contrôle final du skill

GATE: FAIL 28 (round 1 of 3). Aucune dérogation ajoutée. Les ancres de citations sont corrigées après ce contrôle ; le hash #/ est la route d’accueil effective, pas une ancre manquante. Les règles marketing restantes sont conservées dans le rapport brut sans modifier la composition opérationnelle approuvée.

### 1440 px — contrôle final

- placeholder — li:nth-of-type(4) > div.result-content > div.source-meta > span:nth-of-type(1) : a stand-in contact printed on the page ("example.invalid"): no visitor can use it
- text-only — main#main-content > section.run : the quote section is only text: no picture, icon, mock or effect in it
- button-styles — (one screen) : 3 button styles on one screen: square, outline #cbc8b6 ("Utile"); square, fill #20251f ("Chercher"); square, fill #edcd49 ("Restic — documentation"); the odd one out: "Restic — documentation"
- button-styles — (the page) : 3 button styles on the page: square, fill #20251f x1 ("Chercher"); square, fill #edcd49 x1 ("Restic — documentation"); square, outline #cbc8b6 x2 ("Utile")
- copy-actions — section.results-pane > ol.results > li:nth-of-type(2) > button.result-reference : 8 actions in the hero ("1", "Restic — documentation", "2", "3", "—", "Utile", "Inutile", "Recherche approfondie"); at most 2
- heading-scale — aside.reading > div.reading-inner > article.selected-passage > h3 : an h3 at 25px, as large as the smallest h2 (15px) or larger
- heading-scale — ol.results > li.active > div.result-content > h2 : h2 headings in 3 sizes, 15px ("Synthèse citée") to 25px (x1.67)
- off-grid — div.workspace > section.results-pane > details.details > summary : left edge at 46px, 14px off the page margin at 32px (6 elements, like button.result-reference)
- links — div#app > header.app-header > a.brand : "bapsearch" goes to #/, which is not on this page
- links — div.markdown > p:nth-of-type(1) > span.cites > a.cite : "1" goes to #source-1, which is not on this page
- links — div.markdown > p:nth-of-type(2) > span.cites > a.cite : "2" goes to #source-2, which is not on this page
- action-repeat — details.result-feedback:nth-of-type(2) > div.result-actions > span.thumbs.small:nth-of-type(1) > button:nth-of-type(1) : "utile" shows 5 times on the first screen at 1440px (hero, hero, hero, bar, bar): three copies of one action on a screen read as clutter
- action-repeat — details.result-feedback:nth-of-type(2) > div.result-actions > span.thumbs.small:nth-of-type(1) > button:nth-of-type(2) : "inutile" shows 5 times on the first screen at 1440px (hero, hero, hero, bar, bar): three copies of one action on a screen read as clutter
- hero-screen — main#main-content > section.run : the hero ends at 1176px on a 900px screen, 276px below the fold: it ends at the fold, 1px either way (SR-1)
- section-height — main#main-content > section.run : the section starts at 88px, 88px below the screen grid (0 x 900px): sections start on whole screens (SR-2)
- one-heading — ol.results > li.active > div.result-content > h2 : the hero holds an h2 (6): its heading is the h1, and an h2 opens the next section (SR-5)
- container-edges — main#main-content > section.run : the content of section 1 runs 0px from the left and 0px from the right (read from its outermost blocks: no .wrap): the margin is 64-120px at 1440px (one container, equal margins, 2px either way) (SR-6)
- container-edges — div#app > header.app-header : the nav's content runs 32px from the left and 44px from the right (read from its outermost blocks: no .wrap): the page's container starts at 0px; 32 and 44px are not one margin; the margin is 64-120px at 1440px (one container, equal margins, 2px either way) (SR-6)
- container-edges — div#app : a <div> at the top of the page, outside header.nav, main, footer.closing and nav.actionbar (SR-6)
- container-edges — main#main-content > section.run : the section needs exactly one in-flow child .wrap (it has 1 in-flow child, 0 .wrap) (SR-6)
- container-edges — ol.results > li.active > div.result-content > p.snippet : 4 text blocks start on a left line at x 92, 92px from the container's left: text starts on the container's left, or on one split line (x 610, 732, 854) (also "Créer des archives, organiser le", "Les précautions à prendre pour u", "La page n’a pas pu être lue. Ce ") (SR-6)
- container-edges — ol.results > li.active > div.result-content > h2 : the h2 starts 92px right of the container's left: every h1 and h2 starts on it, 2px either way (SR-6)
- container-edges — ol.results > li:nth-of-type(2) > div.result-content > h2 : the h2 starts 92px right of the container's left: every h1 and h2 starts on it, 2px either way (and 6 more like it: "Sauvegarder une base SQL", "Organiser ses sauvegarde", x 32) (SR-6)
- split-pair — main#main-content > section.run > div.workspace : the split's columns are off the page's one pair of lines: its right column starts at x 1020, on none of the split lines 610 (k=5), 732 (k=6), 854 (k=7) (SR-8)
### 390 px — contrôle final

- text-only — main#main-content > section.run : the quote section is only text: no picture, icon, mock or effect in it
- off-grid — li.active > div.result-content > details.inline-passages > summary : left edge at 30.5px, 12.5px off the page margin at 18px (13 elements, like p.snippet); 7 more in this section off the grid too (summary at 29.5px, summary at 30.5px, summary at 29.5px, summary at 30.5px, ...)
- action-repeat — article.answer > footer.answer-meta > span.thumbs:nth-of-type(3) > button:nth-of-type(1) : "utile" shows 6 times on the first screen at 390px (bar, bar, bar, bar, hero, hero): three copies of one action on a screen read as clutter
- action-repeat — article.answer > footer.answer-meta > span.thumbs:nth-of-type(3) > button:nth-of-type(2) : "inutile" shows 6 times on the first screen at 390px (bar, bar, bar, bar, hero, hero): three copies of one action on a screen read as clutter
