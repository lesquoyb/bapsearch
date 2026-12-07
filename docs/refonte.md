# Refonte de bapsearch — document de conception

> Statut : **proposition à valider** (2026-12-04). Rien n'est implémenté.
> Ce document sert de référence pour la refonte, livrée bloc par bloc (§ 14).

## 1. Objectifs et contraintes

- **Moteur de recherche self-hosted** : afficher vite des résultats dans un bon
  ordre, puis une réponse courte, sourcée, écrite rapidement.
- **Local d'abord, matériel modeste** : doit tourner sur une petite machine. On
  évite de multiplier les modèles (un LLM génératif + au plus un petit modèle de
  décision).
- **Modèles hors de l'application** : bapsearch parle à des API ; il n'embarque,
  ne télécharge et ne pilote plus aucun modèle. OpenAI-compatible d'abord,
  Anthropic et Gemini ensuite.
- **Événementiel partout** : aucun composant n'interroge un autre en boucle pour
  savoir si quelque chose a changé.
- **Aucune limite arbitraire** : une seule source de vérité pour les tailles (le
  contexte réel du modèle), aucune troncature silencieuse.
- **Traçabilité** : chaque décision et chaque retour utilisateur est enregistré,
  pour mesurer, déboguer et plus tard entraîner nos propres modèles de décision.
- **Bloc par bloc** : chaque bloc fonctionne, est testé et mesuré avant le suivant.

## 2. Diagnostic de l'existant (pourquoi refonder)

Chiffres tirés de `logs/backend.jsonl` (mars–avril 2026, ancien code) ; les
causes sont toujours présentes dans le code actuel.

| Problème | Preuve | Effet |
|---|---|---|
| Polling généralisé | 95 k `GET /summaries`, 65 k `/results`, 69 k `/llama-status`, 45 k reconnexions de `/answer/stream` | CPU gaspillé, bugs d'état, contention |
| Une seule connexion SQLite pour toute l'appli | `db.SetMaxOpenConns(1)`, pas de WAL (`main.go`) | chaque poll bloque les écritures du pipeline |
| La réponse attend **toutes** les pages | `WaitForAnswerReady` relit la base toutes les 750 ms jusqu'à `ready`, posé après le dernier fetch (10 s) + rescue (60 s) + embedding | une page lente bloque tout |
| ~30 % des pages perdues au fetch | 242 échecs dont 207 en **403** ; User-Agent `bap-search/0.1` | moins de sources, plus de rescues |
| SearXNG attend son moteur le plus lent | presque tous les moteurs par défaut, `request_timeout: 8` (max 15) + 1 retry | résultats bruts lents |
| Couplage aux conteneurs llama | 256 des 280 échecs de réponse = `503 Loading model` → boucle de reconnexion | réponses en erreur |
| Limites de taille partout | 73 références, ~15 variables d'env, coupes en dur 3000/2500/500/180 chars, `fitMessagesToContext` | sources en erreur « input too large », coupes invisibles |
| Un seul worker de traitement global | `BAP_SUMMARY_WORKERS=1` | deux recherches se mettent en file |
| Extraction Python derrière le GIL | `ThreadingHTTPServer` + trafilatura | les extractions « parallèles » sont sérialisées |
| Mauvais modèle d'embeddings possible sans alerte | copie de travail : `Qwen3.5-0.8B` (modèle de chat) en embeddings | classement quasi aléatoire |

## 3. Architecture cible

```
                 ┌────────────── Caddy (TLS) + forward-auth (Authelia) ──────────────┐
navigateur ──SSE/POST──►                                                             │
client MCP ──Streamable HTTP + jeton──►      bapsearch (binaire Go unique)            │
                 │  ┌──────────┐   ┌────────────┐   ┌────────────┐   ┌───────────┐   │
                 │  │ api/ui   │   │ mcp        │   │ agent      │   │ store     │   │
                 │  │ SSE+POST │   │ outils     │   │ réponse,   │   │ SQLite WAL│   │
                 │  └────┬─────┘   └─────┬──────┘   │ mode avancé│   │ journal   │   │
                 │       └───── bus d'événements ───┴─────┬──────┘   └─────▲─────┘   │
                 │                     │                  │                │         │
                 │  ┌──────────────────▼──────────────────▼────────────────┴──────┐  │
                 │  │ engine : recherche · fetch · extraction · passages · scoring │  │
                 │  └──────┬───────────────────┬────────────────────┬─────────────┘  │
                 └─────────┼───────────────────┼────────────────────┼────────────────┘
                       SearXNG            sites web        fournisseurs de modèles
                                                    (llama.cpp / Ollama / vLLM / Anthropic / Gemini)
```

- **engine** : utilisable seul, sans LLM (recherche, lecture de page, passages
  classés). C'est ce que le MCP expose en premier.
- **agent** : reformulation, réponse citée, vérification de couverture, mode
  avancé. Ne parle aux modèles que via l'interface fournisseurs (§ 4).
- **Un seul binaire Go** (UI compilée embarquée), SQLite, pas de Python ni de
  Node à l'exécution (sous réserve du choix d'extracteur, § 6).

## 4. Fournisseurs de modèles

Deux interfaces seulement, implémentées par des adaptateurs :

```go
type Generator interface { // texte, en streaming
    Stream(ctx context.Context, req ChatRequest) (<-chan Delta, error)
    Info(ctx context.Context) (ModelInfo, error) // fenêtre de contexte réelle
}
type Scorer interface { // décision oui/non → score
    Score(ctx context.Context, instruction, query string, docs []string) ([]float64, error)
}
```

| Adaptateur | Generator | Scorer | Priorité |
|---|---|---|---|
| OpenAI-compatible (llama.cpp, Ollama, vLLM, LM Studio…) | `/v1/chat/completions` | `/v1/rerank` (format Jina/Cohere) si dispo, sinon LLM en oui/non, sinon BM25 | **bloc 0** |
| Gemini | via son endpoint OpenAI-compatible ; contexte et comptes par l'API native | idem (pas de rerank natif) | **bloc 9** |
| Anthropic | Messages API native (streaming, SDK Go officiel) | pas d'embeddings ni de rerank → décisions locales | **bloc 9** |

La fenêtre de contexte est **lue sur le serveur** quand il l'expose
(llama.cpp `/props`, Ollama `/api/show`, Gemini `models.get`), sinon déclarée
une fois dans la config. Un **test au démarrage** vérifie que le scorer classe
correctement des paires connues (aurait détecté le modèle de chat utilisé en
embeddings) et publie un avertissement sinon.

## 5. Sobriété en modèles

Aujourd'hui : 3 rôles (réponse, embeddings, réécriture). Cible :

- **Niveau 0 — un seul modèle** : le LLM génératif (2–4 B quantisé). Tri des
  résultats et passages en **BM25** (aucun modèle) ; le LLM ne sert de juge
  oui/non (1 token, logprobs quand le serveur les expose) que sur une poignée de
  candidats, car c'est cher sur CPU.
- **Niveau 1 — recommandé** : + **un petit modèle de décision** (cross-encoder
  multilingue, ~0,1–0,6 B, quelques centaines de Mo), servi par le même serveur
  (llama.cpp `--reranking`). Avec des instructions différentes, ce seul modèle
  fait **toutes** les décisions : pertinence d'un résultat, d'un passage,
  couverture d'une sous-question. La phrase « L'utilisateur veut savoir : X ;
  ce passage contient-il une partie de la réponse ? » est exactement son format.
- **Pas de modèle d'embeddings obligatoire.** Il ne redeviendrait utile que pour
  chercher dans un gros volume local (historique, cache de pages), plus tard.
- **Reformulation** : faite par le LLM génératif, pas par un modèle dédié.
- **Plus tard** : notre propre modèle de décision (§ 10), même interface `Scorer`.

## 6. Recherche simple — le pipeline

Chaque étape publie ses événements dès qu'elle a quelque chose ; rien n'attend
la fin d'une autre étape sans nécessité.

1. **Requête reçue** → recherche SearXNG avec la requête brute. La
   reformulation par le LLM (1–3 autres requêtes) n'est faite **qu'en
   repli**, quand cette recherche ne laisse rien pour répondre (mesuré au
   bloc 4, n° 15) : jamais sur le chemin des premiers résultats.
2. **Résultats bruts affichés** dès la réponse de SearXNG.
3. **Réordonnancement** : scoring titre + extrait contre le besoin (ou la
   requête brute si la reformulation n'est pas encore là) → événement `reorder`.
4. **Fetch des meilleurs résultats** avec une **échéance globale** (quelques
   secondes, pas par page) ; vrai User-Agent de navigateur ; cache des pages
   limité à la conversation (relances, mode avancé) ; le rescue navigateur furtif n'est **jamais** sur ce chemin
   (réservé au mode avancé, optionnel).
5. **Extraction** → texte structuré (titres, listes, tableaux), puis
   **découpage en passages** (par section/paragraphes, taille dérivée du
   contexte du scorer : un passage tient toujours par construction).
6. **Scoring des passages** contre le besoin.
7. **Réponse** dès que les meilleurs passages sont là (pas toutes les pages) :
   LLM instruct, température 0,1–0,2, pas de thinking, streaming, citations
   `[n]` reliées aux passages.
8. **Vérification de couverture** (§ 8) → proposer le mode avancé si besoin.

**SearXNG, en progressif** : au lieu d'une requête qui attend le moteur le
plus lent, une requête **par moteur** en parallèle (paramètre `engines=`),
liste blanche de moteurs rapides et fiables, timeout ~2–3 s, pas de retry.
Chaque moteur qui répond publie ses résultats, fusionnés par RRF (reciprocal
rank fusion). Configuré par nous, mesuré au bloc 1.

**Extraction — choix des outils** (état de l'art fin 2026, à confirmer sur
notre corpus `bench/`) :

| Outil | Constat | Pour nous |
|---|---|---|
| trafilatura (Python) | toujours parmi les meilleurs sur les benchmarks indépendants | référence actuelle, mais Python + GIL |
| **go-trafilatura** | portage Go à parité de qualité avec la version Python, plus rapide avec les extracteurs de repli intégrés | **candidat principal** : in-process, plus de sidecar Python |
| rs-trafilatura (Rust) | meilleur score sur le benchmark WCXB (dev), avantage qui ne tient pas sur le split held-out | intéressant, mais FFI ou sidecar |
| Readability (Mozilla / go-readability) | très bon rappel, mais 4× plus de boilerplate | repli |
| Resiliparse | ~8× plus rapide que trafilatura, qualité proche, faible sur les pages à listes (recettes…) | non (Python/C++) |
| Defuddle | récent, pas de benchmark publié | à surveiller |
| LLM d'extraction (MinerU-HTML 0,6 B, ReaderLM-v2 1,5 B) | gain surtout sur les pages de listings ; ReaderLM-v2 sous les heuristiques | non : un modèle de plus par page |

Critère de choix au bloc 1 : sur notre corpus, **les passages utiles sont-ils
présents** (rappel), bruit (menus), structure conservée, temps, et
déployabilité (pas de runtime en plus).

## 7. Budget de contexte — aucune limite arbitraire

- **Une seule source de vérité** : la fenêtre de contexte réelle de chaque
  modèle (§ 4).
- **Un seul calcul** : `contexte − prompt système − question − réserve de
  réponse = place pour les passages` ; on remplit par score décroissant.
  L'historique de conversation entre tant qu'il tient (les plus anciens
  sortent d'abord).
- **Aucune coupe silencieuse** : un événement `budget` dit ce qui a été fourni
  et écarté (« 12 passages fournis, 4 écartés faute de place »), visible dans
  l'UI et les traces.
- **Compter les tokens sans tokenizer embarqué** : `/tokenize` quand le
  serveur l'offre (llama.cpp) ; sinon un ratio caractères/token calibré en
  continu sur le `usage.prompt_tokens` que renvoie chaque appel. La marge de
  sécurité découle de l'erreur observée, pas d'une constante.
- **Pas de `max_tokens` de réponse arbitraire** : la réponse dispose du reste
  du contexte (une réserve minimale est garantie par le calcul).
- **Réglages restants** : URL/nom des modèles, température, nombre de sources,
  échéances de fetch. Tout le reste est dérivé.

## 8. Question non répondue → mode avancé

Fini les listes de phrases (`followUpSearchTrigger`) et le marqueur
`<<NEED_MORE_SEARCH>>` dans le flux. Deux signaux explicites :

- **Avant de répondre** : si les meilleurs passages ont un score faible, on le
  dit et on propose le mode avancé au lieu de générer une mauvaise réponse.
- **Après la réponse** : courte vérification structurée (JSON : couvert /
  partiel / non + ce qui manque), par le scorer ou le LLM.

**Mode avancé** : découpage en sous-questions → recherches en parallèle →
passages scorés par sous-question → boucle de contrôle : relancer des requêtes
mieux formulées pour les sous-questions non couvertes, jusqu'à couverture ou
budget (itérations / temps) épuisé → synthèse citée. L'UI montre les
sous-questions et leur état en direct. Le rescue navigateur furtif (optionnel)
peut servir ici.

## 9. Architecture événementielle

- **Run** : chaque recherche, relance ou mode avancé est un *run* avec un
  **journal d'événements** append-only, numérotés.
- **Bus en mémoire** (canaux Go) : les étapes publient ; les abonnés sont le flux
  SSE du navigateur, les notifications de progression MCP et l'écrivain SQLite.
  Plus aucune boucle « relire la base jusqu'à ce que le statut change ».
- **SQLite en WAL** : un écrivain dédié (écritures groupées), lectures
  concurrentes. Fin de la connexion unique partagée.
- **Navigateur** : **une** connexion SSE par run, reprise sans perte ni doublon
  après coupure (`Last-Event-ID` rejoué depuis le journal) ; actions par POST
  (chercher, annuler, feedback). Zéro `setInterval`. Servi en **HTTP/2** par
  le proxy : en HTTP/1.1, un navigateur plafonne à 6 connexions par domaine,
  et quelques onglets ouverts suffisent à bloquer les flux SSE.
- **Annulation** : annuler le contexte du run, propagé à toutes les étapes.
- **Santé des modèles** : passive (déduite des vrais appels) + sonde au
  démarrage et après échec avec backoff ; un `503 Loading model` est réessayé
  côté serveur, et l'UI reçoit un seul événement « modèle en chargement ».
- **Ressources** : sémaphores par ressource (slots du serveur LLM, fetchs
  concurrents) ; la position en file est publiée comme événement.
- **Le même journal sert** à l'UI en direct, à rejouer l'historique à
  l'identique, au débogage et aux données d'entraînement (§ 10).

Événements (première liste) : `run.started`, `query.reformulated`,
`results.raw`, `results.reordered`, `page.fetched` / `page.failed`,
`passages.scored`, `budget`, `answer.delta`, `answer.citation`,
`coverage.checked`, `run.done` / `run.failed` / `run.cancelled` ; mode avancé :
`plan.subquestions`, `subquestion.updated`.

## 10. Traces, feedback et modèle de décision maison

- **Tout est tracé dès le bloc 0** (c'est le journal du § 9) : chaque décision
  avec son entrée (besoin, passage), le modèle, le score, la décision prise.
- **Signaux implicites** : passage cité dans la réponse, source cliquée,
  relance en mode avancé, requête reformulée par l'utilisateur.
- **Signaux explicites** : 👍/👎 sur la réponse ; « utile / inutile » sur une
  source ou un passage.
- **Export** : `bapsearch export-dataset` → JSONL (paires/triplets besoin,
  passage, label) prêt pour l'entraînement. Tout reste local ; l'export est
  manuel.
- **Plus tard — notre modèle de décision** : affiner un petit encodeur
  multilingue (ou en entraîner un) sur ces données ; étiquettes = feedback +
  éventuellement un « professeur » (LLM plus gros, local ou distant) qui étiquette
  hors ligne les paires journalisées (distillation). Même interface `Scorer`,
  comparé sur le jeu d'évaluation du bloc 0 avant de remplacer quoi que ce soit.

## 11. MCP

Transport Streamable HTTP (SDK Go officiel), authentifié par jeton bearer
(les clients MCP ne passent pas par la page de login). Outils :

| Outil | Sans LLM ? | Rôle |
|---|---|---|
| `search` | oui | résultats réordonnés |
| `read_page` | oui | texte propre d'une URL |
| `find_passages` | oui (scorer ou BM25) | question → meilleurs passages sourcés |
| `answer` | non | réponse citée |
| `deep_research` | non | mode avancé, progression notifiée |

## 12. Authentification

Pas de code maison : le backend ne gère plus de mots de passe. Caddy (TLS
auto) + **Authelia** en forward-auth par défaut (léger, fichier d'utilisateurs,
2FA/passkeys) ; doc pour Authentik si déjà en place. Pour un usage
personnel, **ne pas exposer du tout** et passer par Tailscale/WireGuard est
souvent le plus simple et le plus sûr : on le documente comme option. Le backend
lit `Remote-User` **uniquement** depuis le proxy et n'est pas exposé
directement (aujourd'hui il publie son port, ce qui permet de contourner le proxy).

## 13. Images

1. Carrousel des images des sources retenues (`og:image`, images principales
   extraites) : zéro coût de modèle.
2. Option désactivée par défaut : un modèle VL choisit/décrit les images
   pertinentes (chaque image coûte des centaines de tokens).

## 14. Plan bloc par bloc

| Bloc | Contenu | Validation avant de passer au suivant |
|---|---|---|
| 0 | Branche `refonte`, squelette, config minimale, interface fournisseurs + adaptateur OpenAI-compatible (stream, rerank, découverte du contexte), bus + journal SQLite WAL, harnais de latence, jeu d'évaluation (~30 questions FR/EN) | tests contre faux serveur **et** ton serveur réel ; reprise SSE testée |
| 1 | SearXNG réglé, fetch (UA, échéance globale, cache), extraction (comparatif § 6), passages | corpus `bench/` : rappel mesuré, **zéro erreur de taille**, temps par étape |
| 2 | Scoring : rerank, LLM oui/non, BM25 ; ordre des résultats et passages ; traces | jeu d'évaluation : bons passages en tête, temps |
| 3 | API événementielle (SSE + POST) + MCP `search` / `read_page` / `find_passages` | testé depuis Claude Code en client MCP |
| 4 | Agent : reformulation, réponse streamée citée, budget, vérification de couverture | temps au premier token, citations valides |
| 5 | Nouvelle UI (un flux SSE par run, feedback) | parcours complet sans aucun polling |
| 6 | Mode avancé + MCP `answer` / `deep_research` | questions difficiles du jeu d'éval |
| 7 | Auth (Caddy + Authelia), compose d'exemple des modèles, docs | accès refusé sans login, MCP par jeton |
| 8 | Images, export du dataset | — |
| 9 | Adaptateurs Anthropic / Gemini natifs ; plus tard, modèle de décision maison | — |

## 15. Ce qu'on supprime

Conteneurs et entrypoints llama, téléchargement/sélection de modèles, fichiers
de rôle `current-*-model.txt`, presets matériels, ~15 variables de taille,
mémoire utilisateur, auth par mot de passe et inscription, HTMX + polling,
rescue sur le chemin critique. L'ancien code reste dans l'historique git.

## 16. Revue de la pile technique

Le prototype a servi de preuve de concept ; chaque brique est remise en
question. Critères : sobriété (RAM, CPU, nombre de services), latence,
fiabilité, simplicité de déploiement, maintenance.

| Brique | Aujourd'hui | Alternatives étudiées | Choix proposé | À mesurer |
|---|---|---|---|---|
| Langage serveur | Go | Python (écosystème ML, mais lourd et GIL), Rust (rapide, dev lent), TypeScript/Bun (Readability/Defuddle natifs, runtime lourd) | **Go** : l'appli fait des E/S et de l'orchestration, les modèles sont externes ; binaire unique, cross-compilation ARM triviale | — |
| Base de données | SQLite (modernc), **1 seule connexion**, pas de WAL | PostgreSQL (+ BM25/pgvector : puissant mais un service de plus), DuckDB (analytique, pas fait pour des écritures concurrentes), KV embarqué bbolt/Pebble (pas de requêtes), fichiers JSONL (pas de requêtes) | **SQLite bien utilisé** : WAL, un écrivain dédié + pool de lecteurs ; driver modernc (pur Go), mattn (cgo) seulement si la mesure l'exige | débit du journal d'événements |
| Index / cache | cache mémoire des pages | index plein texte persistant (FTS5, Bleve), base vectorielle | **pas d'index persistant** : revenir sur un sujet déjà exploré n'arrive pas en pratique (formulations, résultats des moteurs et contenu des pages changent). BM25 calculé **en mémoire, par run** ; cache des pages limité à une conversation (relances, mode avancé) | — |
| Source de résultats | SearXNG, une requête qui attend le moteur le plus lent | 4get, MetaGer (moins maintenus), YaCy (index P2P propre, qualité faible), Whoogle (archivé), API payantes (Brave…, pas self-hosted) | **SearXNG en progressif** (§ 6) derrière une interface `SearchProvider` : une API payante pourra s'ajouter pour qui le souhaite | latence par moteur, qualité |
| Fetch | Go `net/http`, UA `bap-search/0.1` | — | Go `net/http`, en-têtes de navigateur réalistes, HTTP/2, compression, cache conditionnel (ETag) | taux de succès sur le corpus |
| Pages rendues en JS | Scrapling/camoufox (~2,2 Go), opt-in | Chrome headless (chromedp), Playwright, **Lightpanda** (navigateur headless léger en Zig, compatible CDP, mémoire très inférieure à Chrome d'après ses propres benchs, jeune, AGPL) | **Lightpanda à tester** pour le rendu JS, hors chemin critique ; le module anti-blocage reste optionnel comme aujourd'hui | couverture réelle sur nos sites |
| Extraction | trafilatura Python + sidecar | § 6 | **go-trafilatura** favori | rappel des passages utiles |
| Découpage, comptage de tokens | aucun découpage ; `/tokenize` fragile | bibliothèques de chunking, tokenizers embarqués | découpage maison par sections/paragraphes ; comptage calibré (§ 7) | — |
| Classement | cosinus d'embeddings | — | BM25 en mémoire + RRF entre moteurs + `Scorer` (§ 4–5) | jeu d'évaluation |
| Serveur de modèles (côté utilisateur) | 2 conteneurs llama.cpp pilotés par l'appli | Ollama (pratique, **pas de rerank natif** : repli LLM oui/non), vLLM (GPU, lourd), LM Studio | **llama.cpp `llama-server`** en exemple par défaut ; son **mode routeur** sert plusieurs modèles derrière un seul endpoint (rerank via le routeur à vérifier, sinon 2 instances) ; Ollama et vLLM documentés | rerank via le routeur |
| Transport temps réel | SSE + polling HTMX | WebSocket (bidirectionnel inutile ici, pas de reprise native), WebTransport (immature) | **SSE** avec `Last-Event-ID`, actions en POST, HTTP/2 | — |
| Bus d'événements | aucun (base relue en boucle) | NATS embarqué (persistance, rejeu, mais surdimensionné), Redis (un service de plus) | **canaux Go en mémoire + journal SQLite** | — |
| UI | templates Go + HTMX + ~1 700 lignes de JS inline | **Datastar** (piloté serveur via SSE, sans build, SDK Go ; mais l'UI aurait son propre protocole de patchs HTML à côté du JSON de l'API/MCP), React/Vue (plus lourds) | **Svelte 5**, compilé en fichiers statiques embarqués dans le binaire : l'UI consomme le **même flux JSON** que tout client de l'API ; Node seulement au build | poids du bundle |
| Rendu Markdown | serveur (goldmark + bluemonday) | — | côté client, incrémental pendant le streaming, assaini | — |
| Reverse proxy | nginx (doc) | Traefik (orienté labels Docker), nginx | **Caddy** : TLS auto, HTTP/2-3, `forward_auth` natif, config courte, SSE sans réglage spécial | — |
| Auth | mots de passe maison + oauth2-proxy/Authentik optionnels | Authentik, Keycloak, Zitadel (lourds), Pocket ID (passkeys, OIDC), tinyauth (très léger), Tailscale (pas d'exposition) | **Authelia** par défaut ; tinyauth si ultra-léger ; Tailscale documenté (§ 12) | — |
| MCP | aucun | `mark3labs/mcp-go` | **SDK Go officiel** (Streamable HTTP) | — |
| Configuration | env + table settings + presets, valeurs par défaut dupliquées | — | fichier unique (TOML) + surcharge par env pour l'infra ; préférences utilisateur en base via l'UI ; une seule déclaration des valeurs par défaut | — |
| Observabilité | JSON maison (`backend.jsonl`, `llm.jsonl`) | OpenTelemetry + collecteur (un service de plus), Prometheus | `slog` JSON sur stdout + **chronologie par run** tirée du journal (durée de chaque étape), page de debug ; OpenTelemetry en option plus tard | — |
| Packaging | compose + image Python + llama | — | image Go **sans Python** (si go-trafilatura retenu), multi-arch amd64/arm64 ; binaire utilisable aussi sans Docker | taille d'image, RAM au repos |
| Tests | Go + faux serveurs | — | conserver les faux serveurs + jeu d'évaluation + harnais de latence ; smoke test UI | — |
| Entraînement (plus tard) | — | — | outillage Python **hors ligne** dans `training/` (non déployé), modèle exporté en GGUF pour llama.cpp | — |

## 17. Choix par défaut (à confirmer)

1. Même dépôt, branche `refonte`.
2. Go, binaire unique, image sans Python.
3. SQLite en WAL (driver modernc), pas d'index persistant.
4. SearXNG interrogé moteur par moteur, en progressif.
5. Extracteur choisi par mesure au bloc 1 (go-trafilatura favori) ; Lightpanda
   testé pour le rendu JS, hors chemin critique.
6. UI : Svelte 5 compilé et embarqué, sur le même flux JSON que l'API.
7. Caddy + Authelia, Tailscale documenté.
8. llama.cpp `llama-server` (mode routeur) comme serveur de modèles d'exemple.
9. On garde les conversations (relances sur les mêmes sources), on supprime la
   mémoire utilisateur.
10. Modèle de décision par défaut choisi par mesure au bloc 2 parmi des
    cross-encoders multilingues de 0,1 à 0,6 B.

## 18. Avancement

### Bloc 0 — fondations : fait (commit `2cb1449`)

Livré :

- **Config** (`internal/config`) : un fichier TOML + 8 variables d'env
  listées en un seul endroit ; une clé inconnue est une erreur (une ancienne
  `max_tokens` ne passe plus en silence) ; aucune taille configurable.
- **Store** (`internal/store`) : SQLite en WAL, un écrivain unique qui
  regroupe naturellement les écritures (sans minuterie ni taille de file), un
  pool de lecteurs ; une écriture fautive ne fait pas échouer son lot ; au
  démarrage, les runs laissés « en cours » par un arrêt brutal sont clos.
  Schéma unique versionné, **sans migration** (la rétrocompatibilité n'est
  pas un objectif) : une base d'une autre version, ou un fichier étranger,
  est refusée au démarrage avec un message qui dit quoi faire.
- **Bus d'événements** (`internal/events`) : journal par run + curseurs
  réveillés à chaque ajout ; un lecteur lent ne bloque ni ne perd rien ; un
  run fini quitte la mémoire seulement une fois son dernier événement écrit,
  puis est rejoué depuis la base.
- **Runs** (`internal/runs`) : exactement un événement terminal par run
  (fin, erreur, annulation, panique, arrêt du serveur).
- **API** (`internal/api`) : flux SSE par run, reprise par `Last-Event-ID`
  sans perte ni doublon, `204` quand le client a tout (EventSource arrête de
  se reconnecter), annulation en POST.
- **Adaptateur OpenAI-compatible** (`internal/llm/openai`) : streaming,
  raisonnement séparé (`reasoning_content`, `reasoning`, et bloc `<think>`
  laissé dans le contenu, même coupé entre deux morceaux), attente du
  « Loading model » avec un seul signal, erreurs de dépassement de contexte
  typées (llama.cpp, vLLM), contexte réel découvert (config → llama.cpp
  `/props` → `/v1/models` → Ollama `/api/ps` → `/api/show`, sinon erreur
  explicite), comptage de tokens exact (`/apply-template` + `/tokenize`) ou
  calibré sur l'usage réel, scorer `/rerank` qui refuse un score manquant.
- **`bapsearch check`** : vérifie streaming, thinking désactivé, contexte,
  comptage, et que le scorer classe le document pertinent devant l'autre. Un
  modèle qui passe toute sa réponse à réfléchir échoue avec la cause et le
  remède, pas un simple « réponse vide ».
- **Tests d'intégration** (`internal/llm/openai/integration_test.go`) :
  lancés seulement si `BAPSEARCH_TEST_GENERATOR_URL` /
  `BAPSEARCH_TEST_SCORER_URL` pointent vers de vrais serveurs.
- **`bapsearch timeline <run>`** : chronologie de latence d'un run, tirée du
  journal (harnais de mesure des blocs suivants).
- **Jeu d'évaluation** (`eval/questions.jsonl`) : 32 questions FR/EN, 7
  types (faits, explications, pratiques, technique, comparaisons, multi-sauts,
  sans réponse).

Validé : tous les tests passent, y compris sous `-race` ; test de fumée du
binaire (`serve`, `/healthz`, 404, `check` face à un serveur absent).

**Validé contre de vrais serveurs** (llama.cpp b12977, CPU, Windows) :
générateur Qwen3.5-0.8B Q8_0 (`-c 8192`), scorer bge-reranker-v2-m3 FP16
(`--rerank`).

- `bapsearch check` passe entièrement : premier token 85 ms à 1,4 s selon la
  charge, 7 à 18 tok/s ; contexte 8192 découvert via `/props`
  (`default_generation_settings.n_ctx`, le `n_ctx` de premier niveau est
  vide) ; comptage exact ; les deux cas de classement FR/EN passent.
- Tests d'intégration : le comptage exact est **égal** au `prompt_tokens`
  renvoyé par le serveur ; le dépassement de contexte réel est reconnu et
  typé (32 781 tokens pour 8 192) ; la sortie contrainte par schéma JSON est
  valide ; le scorer classe le passage pertinent devant l'autre.

Trouvé en route :

- Le modèle de chat des GGUF Qwen3.5 ouvre **toujours** `<think>` et ignore
  `enable_thinking=false` ; ni `--reasoning off`, ni `--reasoning-budget 0`,
  ni un champ par requête n'y changent rien. Remède : un modèle de chat qui
  respecte l'interrupteur (`contrib/chat-templates/qwen3.5-thinking-switch.jinja`,
  servi avec `--jinja --chat-template-file`). `check` détecte le cas et
  l'explique.
- Le `/rerank` de llama.cpp renvoie des **logits bruts** (7,47 contre −11,04),
  pas des probabilités : tout seuil de décision (bloc 2) devra normaliser
  (sigmoïde) ou se calibrer par modèle.

Ménage (pas de rétrocompatibilité) : retirés de la branche l'ancienne doc
(`docs/*.md` sauf ce document), `docker/`, les fichiers de rôle des modèles
(`models/*.txt`) et `logs/` ; `models/`, `logs/`, `database/` et `backend/`
sont ignorés pour que les fichiers locaux restent sur le disque. README
réécrit pour le seul nouvel état.

**Pas encore validé** : Ollama et vLLM (aucune instance disponible ici) ; le
choix du modèle de décision reste au bloc 2.

### Bloc 1 — recherche, fetch, extraction, passages : fait (commits `bf18128`, `005e3bc`, `c1aa5ec`)

Livré (testé contre faux serveurs, `-race`, puis mesuré sur corpus réel) :

- **Recherche** (`internal/search`) : SearXNG interrogé **moteur par moteur
  en parallèle** ; chaque moteur qui répond publie la liste fusionnée par
  RRF (k = 60) ; un moteur lent ou bloqué ne retient rien ; la raison
  d'échec de chaque moteur est remontée (captcha, accès refusé…) ;
  dédoublonnage d'URL (www, slash final, paramètres de pistage).
  Réglages SearXNG dédiés : `contrib/searxng/settings.yml` (JSON, pas de
  limiteur, 3 s par moteur, pas de retry).
- **Fetch** (`internal/fetch`) : échéance **globale** portée par le contexte
  (pas de timeout par page) ; en-têtes de navigateur ; HTTP/2 ; cookies par
  session ; **cache limité à la session** (une URL téléchargée une fois,
  requêtes concurrentes partagées ; une échéance dépassée n'est pas mise en
  cache) ; conversion UTF-8 par l'en-tête HTTP ou la déclaration du document,
  jamais par devinette statistique ; échecs classés (`blocked`, `http`,
  `unsupported`, `deadline`, `network`, `too_large`). Seule garde non dérivée :
  32 Mio de HTML, protection mémoire qui **échoue bruyamment** et ne tronque
  jamais (une longue page Wikipédia fait ~2 Mo).
- **Extraction** (`internal/extract`) : go-trafilatura (3 variantes : base,
  avec repli, rappel) et go-readability, derrière une interface commune ; une
  seule conversion HTML → blocs (titres, paragraphes, listes imbriquées,
  tableaux, code, citations) pour que la comparaison ne porte que sur le
  choix du contenu. Page sans contenu propre → `ErrNoContent`.
- **Passages** (`internal/passages`) : une section n'est jamais coupée en
  travers d'un titre ; les petits blocs d'une section sont regroupés ; un bloc
  trop grand est découpé (lignes, puis phrases, puis mots), **jamais tronqué** ;
  chaque passage est recompté avec le tokenizer du modèle et tient le budget
  par construction ; une ligne de contexte (titre > section) précède le corps.
- **Budget des passages** (`Scorer.PassageBudget`) : limite d'entrée réelle −
  requête (comptée) − surcoût fixe de la paire (mesuré). Vérifié contre le
  vrai reranker : exact au token près (483 passe, 484 est refusé).
- **Moteur de recherche** (`internal/engine`) : une recherche de bout en
  bout, sans LLM, en *run* événementiel. La lecture commence **avant la fin
  de la recherche** : le top N de chaque liste fusionnée est téléchargé
  pendant que les autres moteurs répondent encore (`read.start`, voir bloc 2
  pour le moment exact). Chaque page est extraite puis découpée dès son arrivée ; le
  budget des passages est calculé en arrière-plan pendant la recherche.
  Événements : `results.raw`, `results.done`, `page.fetched`, `page.failed`,
  `page.extracted`, `page.unreadable`, `passages.ready`, `passages.failed`,
  `pages.done` (lues, échouées, lisibles, passages, abandonnées à
  l'échéance).
- **`POST /api/search`** (202 + flux du run) et **`bapsearch search "…"`**
  (événements en direct, puis chronologie).
- **Outils de mesure** : `bapsearch eval engines` (chaque moteur : taux de
  réponse, latences, réponse dans les extraits, apport au top 10) ;
  `eval corpus` (recherche + téléchargement des top N de chaque question sous
  une échéance large, pages et manifeste avec la durée de chaque page, donc
  toute échéance plus courte se juge après coup) ; `eval extract` (rappel :
  la réponse attendue, **présente dans le texte visible** de la page,
  survit-elle à l'extraction ? bruit, temps) ; `eval passages` (découpage au
  budget réel, **erreurs de taille** en scorant tout avec le vrai reranker,
  rang du passage-réponse).

Trouvé en route :

- **La vraie limite du reranker est 512 tokens, pas 8192.** llama.cpp évalue
  une paire requête+passage en un seul lot physique (`-ub`, 512 par défaut) et
  ne l'expose pas dans `/props` ; au-delà, HTTP 500. Exactement le genre
  d'erreur de taille cachée qui faisait échouer le prototype. L'adaptateur la
  **sonde** désormais (une paire d'un token de plus que le contexte : le refus
  donne la limite et le surcoût de la paire), reconnaît ce refus et celui de
  TEI comme erreurs de taille typées, et `check` l'affiche avec le remède
  (`-ub`/`-b`).
- go-trafilatura crée certains éléments sans code d'atome (listes, tableaux
  aplatis sans correction) et renvoie le titre comme « contenu » d'une page
  vide : les deux cas sont gérés et testés.
- **Moteurs bloqués avec l'image SearXNG de mars** (2026.3.17) : duckduckgo
  et startpage → captcha, google/qwant/mojeek → accès refusé, brave → trop de
  requêtes, dès la première requête ; seuls yandex et bing répondaient.
  **Avec l'image 2026.12.3**, mesurés depuis cette machine (32 questions,
  25 moteurs essayés) :

  | moteur | réponses | p50 | p90 | réponse dans les extraits | apport au top 10 |
  |---|---|---|---|---|---|
  | google cse | 100 % | 0,9 s | 1,9 s | 97 % | 125 |
  | yandex | 100 % | 1,5 s | 2,4 s | 93 % | 106 |
  | mwmbl | 84 % | 0,8 s | 1,6 s | 33 % | 66 |
  | fynd | 78 % | 1,2 s | 2,1 s | 20 % | 42 |
  | bing | 41 % | 1,0 s | 1,9 s | 10 % | 36 |
  | brave | 19 % | — | — | 13 % | suspendu (trop de requêtes) |
  | les 19 autres | ~0 % | — | — | — | captcha, accès refusé, erreurs |

  Moteurs par défaut : **google cse, yandex, mwmbl, fynd, bing**. Avec eux :
  aucune question sans résultat, **premiers résultats p50 300 ms, p90
  360 ms**, tous moteurs terminés p50 0,8 s, p90 1,7 s. google cse se fait
  limiter (« too many requests ») après des rafales de mesures ; SearXNG le
  suspend alors (1 h par défaut) : les quatre autres suffisent pour qu'aucune
  question ne reste sans résultat.
- Réglage SearXNG : `ban_time_on_fail: 0` — un délai dépassé ne retire plus
  un moteur des requêtes suivantes (bapsearch n'attend jamais un moteur
  lent) ; un captcha ou un refus d'accès garde sa suspension (ne pas marteler
  un moteur qui bloque, ni dégrader la réputation de l'IP).

**Mesures sur corpus réel** (30 questions à réponse + 2 sans réponse, top 8
de chaque question, 240 pages, `data/eval-corpus`, non versionné) :

- **Fetch** : 188 pages sur 240 (78 %). Échecs : 39 bloquées (403, défis
  anti-robot), 7 erreurs HTTP, 2 réseau, 4 hors délai à 15 s. Durée des pages
  obtenues : p50 1,3 s, p90 2,7 s, max 10 s. Une échéance de 1 s garderait
  29 % des pages, 2 s 59 %, **3 s 72 %, 5 s 78 %** (≈ tout ce qui est
  atteignable), 10 s 78 %. Défaut actuel : 4 s (choix ouvert ci-dessous).
- **Extraction** (188 pages) :

  | extracteur | pages avec contenu | rappel | temps p50 / p90 | bruit (marqueurs) |
  |---|---|---|---|---|
  | **trafilatura** | 98 % | 95,9 % (70/73) | 7,6 / 21 ms | **67** |
  | trafilatura-fallback | 97 % | 94,5 % (69/73) | 13 / 40 ms | 73 |
  | trafilatura-recall | 98 % | **97,3 % (71/73)** | 7,5 / 23 ms | 82 |
  | readability | 89 % | 89,0 % (65/73) | 5,1 / 18 ms | 94 |

  Le rappel est mesuré sur les 73 pages dont le texte visible contient la
  réponse attendue. go-trafilatura retenu (in-process, plus de sidecar
  Python) ; readability est derrière sur tout sauf la vitesse.
  trafilatura-recall gagne une page sur 73 contre 22 % de bruit en plus :
  défaut **trafilatura**, choix ouvert.
- **Passages** (trafilatura, budget réel du reranker bge-reranker-v2-m3 :
  488 à 502 tokens selon la question) : 184 pages → 1 808 passages, **zéro
  erreur de taille** en les scorant tous avec le vrai reranker. Taille p50
  236, p90 461, max 497 tokens. Découpage (comptage exact `/tokenize` compris)
  : p50 10 ms, p90 70 ms par page — hors du chemin critique.
- **Rang du passage-réponse** (28 questions à réponse ; pour 4, aucun passage
  ne contient la réponse : la recherche ou la lecture l'a manquée) : ordre de
  recherche hit@1 7/28, MRR 0,41 ; **reranker sur tous les passages hit@1
  22/28, MRR 0,81** (22 sur les 24 rattrapables). Mais **38 s par question
  (p50), 89 s (p90), 4 min 26 (max)** sur ce CPU (8 threads, FP16, ~350
  tokens/s) : inutilisable tel quel sur le chemin critique. D'où le
  classement en deux étages du bloc 2.

**Choix ouverts du bloc 1** (implémentés, défaut provisoire, à trancher) :

1. **Échéance de lecture** (`read.deadline`) : 3 s (72 % des pages), **4 s
   (défaut)** ou 5 s (78 %, ≈ tout l'atteignable). Chaque seconde de plus
   retarde d'autant le pire cas de la réponse.
2. **Extracteur** (`read.extractor`) : **trafilatura** (moins de bruit) ou
   trafilatura-recall (+1 page sur 73, +22 % de bruit).
3. **yandex** est le seul moteur, avec google cse, à répondre à 100 % : le
   garder par défaut malgré sa politique de confidentialité ? (Le retirer
   laisse google cse seul fiable, et il se fait limiter.)
4. **Wikipedia / Wikidata** demandent une URL de contact (politique de leur
   API) : `SEARXNG_CONTACT_URL` est à renseigner par l'utilisateur, je n'ai
   rien mis de personnel. Les ajouter aux moteurs une fois renseignée.
5. **Sans scorer (niveau 0)** : fait au bloc 2 avec la première option —
   passages taillés pour le générateur, contexte ÷ `read.sources` (chaque
   page lue a sa part), comptés par son `/tokenize`. L'autre option (sections
   naturelles, coupées seulement au-delà du contexte entier) reste possible
   si la mesure de la réponse (bloc 4) la justifie.


### Bloc 2 — classement : fait

Livré (testé, `-race`) :

- **Classeurs** (`internal/rank`), une seule interface pour toutes les
  façons d'ordonner des passages (ou des résultats) :
  - **BM25 en mémoire**, sur les seuls passages du run (pas d'index
    persistant) : minuscules, accents repliés (« Été » = « ete »), élisions
    françaises (l', d') écartées ; variante **bm25-truncN** (mots coupés à N
    lettres, racinisation sans dictionnaire, toutes langues) ;
  - **rerank** : le modèle de décision (`/rerank`) ;
  - **juge** : le générateur répond oui/non, score = masse de probabilité
    de « oui » contre « non » dans les logprobs du premier token (température
    0, un seul token ; sans logprobs, oui = 1, non = 0, et `check` prévient).
- **Classement en deux étages dans le moteur**, progressif : BM25 ordonne
  tous les passages après chaque page (`passages.ranked`) ; le modèle
  d'affinage note ensuite les meilleurs passages pas encore notés, autant à
  la fois que le serveur a de slots (`passages.scored`), **tête d'abord**,
  jusqu'à ce que tout soit noté ou que `rank.deadline` soit écoulé après la
  dernière page ; le `passages.ranked` final met la tête affinée devant et
  dit combien de passages n'ont pas été atteints. Un modèle en panne laisse
  l'ordre BM25 (`rank.failed`). Aucune taille : la seule borne est le temps,
  comme pour la lecture.
- **Config `[rank]`** : `cheap` (bm25, bm25-truncN), `refine` (rerank par
  défaut avec un scorer, judge, none), `deadline`, `instruction`.
- **`check`** vérifie le juge quand `refine = "judge"` (logprobs présents,
  passage pertinent devant l'autre, FR et EN).
- **`eval rank`** : mêmes passages pour toutes les méthodes (taillés pour le
  scorer), rang du premier passage-réponse (hit@k, MRR) et temps de scoring
  pour l'ordre de recherche, les variantes BM25, rerank et juge sur tout ou
  sur la tête BM25 de plusieurs tailles (cascade), et leur RRF. Les scores
  coûteux et les découpages sont **mis en cache** dans le dossier du corpus :
  une comparaison se relance gratuitement.
- **`eval results`** : quelles pages lire ? Ordres de la liste complète des
  résultats (titre + extrait) : ordre des moteurs, BM25, rerank, RRF avec
  l'ordre des moteurs, fusions pondérées par moteur ; compte les pages qui
  contiennent la réponse parmi les `read.sources` lues. `eval corpus`
  enregistre désormais la liste complète des résultats (`results.jsonl`).
- **Fusion pondérée par moteur** (`search.weights`) : les moteurs qui
  renvoient souvent des pages hors sujet sont entendus moitié moins (défaut :
  mwmbl, fynd et bing à 0,5). Une liste de moteurs propre à la config part
  sans poids ; ses poids remplacent ceux par défaut.
- **Début de la lecture** (`read.start`) : vu en vrai sur « Quelle est la
  capitale de l'Australie ? » — le premier moteur à répondre (rapide mais
  faible) renvoyait des pages vietnamiennes hors sujet, aussitôt
  téléchargées, découpées et classées. Désormais **`majority`** (défaut) :
  la lecture commence quand les moteurs qui ont répondu pèsent au moins
  autant que ceux qui cherchent encore (un moteur en échec ne compte ni d'un
  côté ni de l'autre) ; `first` (ancien comportement) et `all` restent
  possibles. Coût : quelques centaines de ms avant la première page (google
  cse p50 0,3 s, yandex 0,8 s), contre des téléchargements et des passages
  parasites. Choix ouvert.
- **Niveau 0 (pas de scorer)** : les passages sont taillés pour le
  générateur (`passages.ContextShare` : contexte ÷ `read.sources`, comptage
  par son `/tokenize`) et classés par BM25 seul ; `serve` calcule ce budget
  au démarrage (`warmed_up`) pour que la première recherche ne l'attende pas.

**Mesures** — corpus top 20 (`data/eval-corpus-20` : 625 résultats, 80 %
téléchargés ; échéance 3 s → 76 %, 5 s → 79 %, cohérent avec le premier
corpus), listes complètes enregistrées.

*Quelles pages lire* (`eval results`, 30 questions à réponse ; une page
« réponse » contient la réponse attendue après extraction ; un résultat au-delà
des 20 premiers n'a pas été téléchargé et compte comme sans réponse, donc les
gains ci-dessous sont des minorants) :

| ordre | 4 pages lues : pages-réponses | ≥ 1 réponse | 8 pages lues : pages-réponses | ≥ 1 réponse | MRR 1re réponse |
|---|---|---|---|---|---|
| fusion actuelle (5 moteurs, poids égaux) | 41 | 25/30 | 74 | 26/30 | 0,52 |
| **fusion pondérée (faibles à 0,5)** | **65** | 26/30 | **113** | 27/30 | **0,78** |
| google cse + yandex seuls | — | — | 113 | 27/30 | 0,75 |
| poids = taux mesurés par moteur | 65 | 26/30 | 113 | 27/30 | 0,78 |
| BM25 (titre + extrait) seul | 44 | 23/30 | 73 | 26/30 | 0,58 |
| RRF(fusion actuelle, BM25) | 60 | 26/30 | 106 | **29/30** | 0,74 |
| RRF(fusion pondérée, BM25) | 56 | 26/30 | 98 | 28/30 | 0,67 |

Lecture : à 4 pages lues (aucun résultat inconnu dans ce cas), **+59 % de
pages utiles** en pondérant. Pour certaines questions françaises en langage
naturel (« Quelle est la capitale de l'Australie ? »), les moteurs faibles
remontaient des pages hors sujet (« Quelle est mon IP ») dans le top 8 à
poids égal. Des poids génériques (moitié pour les faibles) font aussi bien que
des poids mesurés : pas de surapprentissage sur le jeu d'évaluation, et
retenu par défaut. BM25 sur titre + extrait n'ajoute rien à la pondération.

*Quels passages en tête* (`eval rank`, corpus top 8 : 28 questions, 1 744
passages taillés pour le reranker, **zéro erreur de taille** ; 24 questions
ont un passage-réponse — pour les 4 autres, ni la recherche ni la lecture ne
l'ont trouvé ; « temps » = temps de calcul du reranker FP16 pour les passages
qu'il note, mesuré passage par passage sur ce CPU) :

| méthode | hit@1 | hit@3 | hit@10 | MRR | temps p50 | temps p90 |
|---|---|---|---|---|---|---|
| ordre de recherche | 7/24 | 14/24 | 21/24 | 0,48 | 0 | 0 |
| **BM25** | 12/24 | 20/24 | 24/24 | 0,69 | 0 | 0 |
| bm25-trunc5 (racinisation par troncature) | 14/24 | 20/24 | 23/24 | 0,73 | 0 | 10 ms |
| bm25-trunc4 | 13/24 | 20/24 | 23/24 | 0,70 | 0 | 10 ms |
| rerank sur tous les passages | 22/24 | 24/24 | 24/24 | 0,94 | 41,5 s | 1 min 44 |
| RRF(BM25, rerank) | 22/24 | 22/24 | 24/24 | 0,94 | 41,5 s | 1 min 44 |
| BM25 → rerank des 5 premiers | 19/24 | 21/24 | 24/24 | 0,85 | 4,0 s | 5,6 s |
| BM25 → rerank des 10 premiers | 21/24 | 23/24 | 24/24 | 0,92 | 8,8 s | 11,9 s |
| **BM25 → rerank des 20 premiers** | 22/24 | 23/24 | 24/24 | **0,95** | 16,8 s | 24,5 s |
| BM25 → rerank des 40 premiers | 22/24 | 24/24 | 24/24 | 0,95 | 28,8 s | 44,4 s |

Lecture :

- **BM25 seul, gratuit, fait déjà beaucoup** : MRR 0,48 → 0,69, le
  passage-réponse est dans les 3 premiers pour 20 questions sur 24 (14 dans
  l'ordre de recherche), dans les 10 premiers pour toutes. Le niveau 0 n'est
  pas un mode dégradé inutilisable.
- **La racinisation par troncature ne vaut pas sa complexité** : +2 hit@1
  pour trunc5, mais elle fait reculer le passage-réponse d'une question
  multi-sauts (coupe du monde 2018 : 8e → 21e). `cheap = "bm25"` reste le
  défaut, les variantes restent disponibles.
- **La cascade tient ses promesses** : le reranker sur les 20 premiers de
  BM25 fait aussi bien que sur tout (0,95 contre 0,94 : BM25 ne perd jamais le
  passage-réponse au-delà du 20e ici) pour 40 % du temps ; sur les 10
  premiers, 0,92 en ~9 s ; sur les 5 premiers, 0,85 en ~4 s. RRF(BM25,
  rerank) n'apporte rien : quand le reranker a noté, il suffit.
- **Le coût fixe la borne** : ~0,8 s par passage (FP16, ~350 tokens/s, passage
  p50 236 tokens). Dans le moteur, l'affinage commence dès la première page
  et dure jusqu'à `rank.deadline` après la dernière : avec la lecture à 4 s
  et `rank.deadline` à 2 s, il dispose d'environ 5 s, soit **les 5 à 6
  premiers passages en FP16**, MRR ≈ 0,85. Les versions quantifiées du
  reranker déplacent ce point (ci-dessous).

*Quel modèle de décision* (mêmes 1 744 passages ; bge-reranker-v2-m3
quantifié localement depuis le FP16 ; « s/passage » = coût moyen sur ce CPU) :

| bge-reranker-v2-m3 | fichier | s/passage | tout noter : MRR | top 5 : MRR, temps p50 | top 10 | top 20 |
|---|---|---|---|---|---|---|
| FP16 | 1,16 Go | ~0,8 | 0,94 | 0,85 — 4,0 s | 0,92 — 8,8 s | 0,95 — 16,8 s |
| Q8_0 | 0,64 Go | ~1,0 | 0,94 | 0,85 — 4,7 s | 0,92 — 11,1 s | 0,95 — 22,8 s |
| **Q4_K_M** | **0,44 Go** | **~0,5** | 0,92 | 0,83 — 2,5 s | **0,92 — 5,7 s** | 0,94 — 12,0 s |

Lecture :

- **Q8_0 est plus lent que FP16 sur CPU** (le déquantifier coûte plus que
  ce qu'il économise en mémoire sur un si petit modèle) : aucun intérêt ici.
- **Q4_K_M va deux fois plus vite que FP16** pour une qualité quasi égale
  (0,92 contre 0,94 en notant tout ; à égalité sur les 10 premiers) : à
  temps égal il affine deux fois plus de passages. **Recommandé sur CPU**, et
  2,6 fois plus léger ; FP16 reste le choix sur GPU, où le coût est
  négligeable.
- **En vrai, moins qu'au banc** : dans une recherche réelle, le reranker
  travaille pendant que les pages sont extraites et découpées, et ralentit
  (~1,4 s par passage contre 0,35 à 0,5 s seul) : **2 à 6 passages affinés**
  avec `rank.deadline` à 2 s (bloc 3), soit plutôt le point « top 5 » du
  tableau (MRR ≈ 0,83) que « top 10 ».
- **`rank.deadline`** : 4 s doublerait à peu près les passages affinés pour 2 s
  de plus avant la réponse. Choix ouvert ; 2 s reste le défaut.

*Niveau 0* (`eval rank -size-for generator` : passages taillés pour le
générateur Qwen3.5, contexte 16 384 ÷ 8 pages = 2 048 tokens au plus, donc
moins de passages et plus longs : 1 293, zéro erreur de taille) : ordre de
recherche MRR 0,50 ; **BM25 0,75** (passage-réponse premier pour 15 questions
sur 24, dans les 3 premiers pour 20) ; bm25-trunc5 0,78. Sans aucun modèle de
décision, le générateur reçoit donc presque toujours le passage-réponse parmi
les premiers.

*Un modèle sur l'ordre des résultats ?* (`eval results` avec le reranker FP16
sur titre + extrait) : rerank seul 92 pages-réponses sur 8 lues (fusion
pondérée : 113) ; RRF(ordre des moteurs, rerank) 121 et 29/30 questions avec
au moins une page-réponse, MRR 0,80 — mais pour **8 s (p50), 17 s (p90)
avant la première page lue**, et la comparaison flatte les ordres proches de
l'ordre des moteurs (les pages que le corpus n'a pas téléchargées comptent
comme sans réponse : 11 pour cet ordre, 34 pour la fusion pondérée). Pas de
modèle sur le chemin des résultats : la fusion pondérée, gratuite, reste.

*Le juge* (le générateur répond oui/non, P(oui) lue dans les logprobs ;
Qwen3.5 Q8_0, contexte 16 384, mêmes passages ; `check` passe : 0,97 contre
0,11 pour 0.8B, 0,98 contre 0,02 pour 2B) :

| affinage du top BM25 | top 5 : MRR, temps p50 | top 10 : MRR, temps p50 | s/passage |
|---|---|---|---|
| reranker Q4_K_M | 0,83 — 2,5 s | **0,92 — 5,7 s** | ~0,5 |
| juge Qwen3.5-0.8B | 0,75 — 11,6 s | 0,89 — 28,4 s | ~2,8 |
| juge Qwen3.5-2B | 0,80 — 22,7 s | 0,83 — 53,5 s | ~5,3 |

Lecture : **sur CPU, le juge n'est pas une alternative au reranker** — 5 à
10 fois plus lent et moins bon (et le 2B fait moins bien que le 0.8B sur
ce jeu ; la cause n'est pas analysée). Dans la fenêtre
d'environ 5 s, il ne jugerait que 1 à 2 passages, autant dire rien de plus
que BM25 (0,69). Sans reranker, mieux vaut **BM25 seul** (niveau 0) que le
juge ; `rank.refine = "judge"` reste possible pour qui a un GPU et pas de
reranker. Le premier passage avait buté sur un `bad allocation` du serveur
llama.cpp (mémoire de la machine, 15 Go, saturée par plusieurs serveurs) :
la mesure a repris depuis le cache des scores.

### Bloc 3 — API et MCP : fait

Livré (testé, `-race`) :

- **`POST /api/search`** démarre un run et répond aussitôt (202, id du run) ;
  tout le reste arrive en événements sur `GET /api/runs/{id}/events` (SSE,
  reprise par `Last-Event-ID`, bloc 0). `{"answer": true}` enchaîne sur la
  réponse citée (bloc 4).
- **MCP** (`/mcp`, Streamable HTTP, SDK Go officiel, v1.3.1 depuis le bloc 9) — `claude mcp add
  --transport http bapsearch http://localhost:8080/mcp` :
  - `search` : passe par le même run que l'UI (journalisé, tracé, annulé si
    le client abandonne) ; rend les résultats lus, les passages classés avec
    leur URL et le classeur qui les a placés, les pages en échec et pourquoi,
    combien de passages restent et combien n'ont pas été affinés ;
  - `read_page` : texte principal d'une URL (titres, listes, tableaux) ;
  - `find_passages` : passages d'une page classés pour une question, avec
    les deux mêmes étages qu'une recherche.
  - Par défaut, `search` rend les passages affinés (sinon un par page lue) et
    `find_passages` les passages affinés (sinon tous) ; `limit` change ça.
- **Test d'intégration** contre un vrai `serve` :
  `BAPSEARCH_TEST_MCP_URL=http://127.0.0.1:8080/mcp go test ./internal/mcpserver -run Real`.

**Validé contre un vrai `serve`** (SearXNG 2026.12.3, reranker
bge-reranker-v2-m3 Q4_K_M, générateur Qwen3.5-2B, tout sur CPU) : le test
d'intégration MCP passe — « Quelle est la capitale de l'Australie ? » en
6,9 s, 11 pages lues, passages classés par le reranker en tête.

Trouvé en route : **les 4 slots du reranker n'apportent rien sur CPU** (un
passage 352 ms, quatre à la fois 1,7 s : les cœurs sont partagés), et le
classement envoyait les passages par lots de 4 : le premier score arrivait
après ~3 s et un lot coupé par l'échéance était perdu en entier — 3 passages
affinés par recherche. Désormais un passage par requête, chaque score gardé
dès qu'il arrive, et l'échauffement de `serve` **mesure** si les slots
partagent le travail (GPU) ou font la queue (CPU) pour choisir le nombre de
requêtes simultanées, sans réglage : 6 passages affinés sur la même
recherche. Pendant la lecture des pages, le reranker ralentit encore (~1,4 s
par passage : extraction et découpage occupent le CPU en même temps).

Le jeton bearer des clients MCP est venu au bloc 7, avec
l'authentification.

### Bloc 4 — réponse citée : fait

Livré (testé contre un faux générateur) :

- **`internal/agent`** : choisit les passages que lit le générateur, écrit
  la réponse en streaming, relie chaque `[n]` à son passage, vérifie ensuite
  que la question a eu sa réponse.
- **Budget, sans taille configurée** : place pour les passages = contexte
  réel du générateur − consignes et question (comptées exactement) − une
  **réserve pour la réponse égale à la part d'une page** (contexte ÷
  `read.sources`, la même que celle d'une page au niveau 0). Les passages
  entrent du meilleur au moins bon tant qu'ils tiennent ; le prompt assemblé
  est recompté exactement et rien ne dépasse. La réponse peut ensuite
  utiliser tout ce que le prompt laisse (`max_tokens` = contexte − prompt).
  L'événement **`budget`** dit quelles sources ont été données (numéro, URL,
  classeur, score, décision, tokens) et combien ont été écartées et pourquoi
  : jugées non pertinentes, pas encore jugées, plus de place.
- **Quels passages** (`answer.passages`) :
  - `relevant` (défaut) : seulement ceux que le modèle de décision a jugés
    pertinents. S'il en a jugé mais aucun pertinent, **pas de réponse**
    (`answer.none`, avec le passage le plus proche) : on le dit au lieu de
    générer une mauvaise réponse (§ 8) ;
  - `unrejected` : tous sauf ceux qu'il a jugés non pertinents ;
  - `all` : tous, dans l'ordre du classement.
  - Sans modèle de décision (niveau 0), tous les passages sont candidats et
    `budget` le dit (`mode_reason`).
  - Décision : le reranker dit oui quand son logit est ≥ 0 (probabilité ≥
    0,5 : llama.cpp renvoie le logit brut), le juge quand P(oui) ≥ 0,5. Le
    classement publie cette décision avec chaque score (`relevant`), utile aux
    traces du futur modèle maison.
- **Streaming** : `answer.delta` à chaque morceau, `answer.citation` dès
  qu'un numéro est cité pour la première fois (un groupe `[1, 2` encore
  ouvert attend son crochet ; `[2-4]` cite 2, 3 et 4 ; un numéro qui ne
  désigne aucune source est marqué invalide), `answer.done` avec le texte,
  les citations valides et invalides, le temps au premier token et l'usage.
- **Vérification de couverture** (`answer.coverage = "generator"`) : après
  la réponse, le générateur rend un JSON contraint `{answered: yes | partly |
  no, missing}` sur la question et la réponse seules (pas les passages : un
  prompt court) → `coverage.checked`. S'il échoue, la réponse reste
  (`coverage.failed`). Pas de reranker pour ça : il mesure la proximité de
  sujet, pas si la question a eu sa réponse.
- **`bapsearch ask "question"`** (= `search -answer`) affiche la réponse en
  direct, le budget et les citations ; `POST /api/search {"answer": true}`.
- **`eval answer`** : rejoue le corpus hors ligne — passages classés comme
  dans une recherche (BM25, puis les scores en cache du modèle de décision
  sur la tête, comme le permettrait `rank.deadline`), une réponse par mode,
  temps au premier token, taille du prompt, réponse juste / absente / fausse,
  citations valides et qui portent le fait, accord de la vérification de
  couverture avec la vérification par mots-clés. Réponses en cache.

**Validé en vrai** (`bapsearch ask`, même installation) — et ce que ça a
changé :

- **Lecture du prompt très lente sur ce CPU** (Ryzen 7 5800HS, 8 threads ;
  `llama-bench` pp512) : Qwen3.5-0.8B 132 tokens/s, Qwen3.5-2B 54, Llama
  3.2 1B 89, SmolLM3 3B (Q4_K_M) 60, Qwen2.5-Coder 1.5B (Q4_K_M) 127 ;
  génération 15 à 32 tokens/s. Premier essai : 7 passages pertinents, 2 100
  tokens de prompt → **premier token à 39 s** avec le 2B. La taille du
  prompt fixe le temps de réponse, bien plus que la recherche (~5 s).
- D'où **`answer.deadline`** (10 s par défaut) : le temps que le générateur
  peut passer à lire le prompt. Les passages entrent tant que leur lecture
  tient, à la vitesse **mesurée** (les `timings` de llama.cpp : à
  l'échauffement, puis à chaque réponse) ; le meilleur passage entre
  toujours ; `budget` dit combien sont restés dehors faute de temps. Même
  logique que `read.deadline` et `rank.deadline` : la seule borne est le
  temps, et elle est annoncée, jamais silencieuse.
- **Citations** : avec les seules consignes, le 2B ne citait **rien**. Un
  exemple traité (question, sources, réponse citée) le fait citer, mais
  répond alors à une question anglaise en français ; **deux exemples, un
  français et un anglais**, le font citer chaque phrase dans la langue de la
  question. Ils sont identiques d'un prompt à l'autre : le cache de prompt de
  llama.cpp ne les lit qu'une fois (519 tokens lus au premier appel, 260 au
  suivant).
- Résultat sur la même question : **premier token à 17,5 s** (contre 46 s),
  « La capitale de l'Australie est Canberra [1]. », citation valide,
  couverture « yes », run complet en 21 s : recherche et lecture 4,9 s,
  affinage jusqu'à 7,0 s, lecture du prompt 10,5 s (1 passage de 441
  tokens ; le 2e ne tenait plus dans les 10 s).

**Mesuré sur le corpus** (`eval answer`, 30 questions FR/EN, BM25 puis le
reranker Q4_K_M sur les 5 premiers, CPU) : 24 questions ont un passage qui
porte la réponse, 6 non (multi-sauts, sans réponse).

| Générateur, mode | Justes | Rien | Fausses | « Pas de réponse » dit (sur 6) | 1er token p50 / p90 | Prompt p50 | Sources p50 | Citent | Fait cité |
|---|---|---|---|---|---|---|---|---|---|
| 2B, relevant@10s | 20/24 | 3 | 1 | 6 | 8,4 s / 11,2 s | 951 | 2 | 15/23 | 13/20 |
| 2B, relevant@0s | 21/24 | 3 | 0 | 6 | 17,8 s / 25,2 s | 1 369 | 4 | 15/23 | 13/21 |
| 2B, all@10s | 21/24 | 0 | 3 | 3 | 9,1 s / 10,3 s | 964 | 3 | 23/30 | 15/21 |
| 0.8B, relevant@10s | 20/24 | 3 | 1 | 4 | 7,6 s / 11,2 s | 1 369 | 4 | 13/23 | 11/20 |
| 0.8B, relevant@0s | 20/24 | 3 | 1 | 4 | 7,1 s / 11,2 s | 1 369 | 4 | 13/23 | 11/20 |
| 0.8B, all@10s | 21/24 | 0 | 3 | 3 | 7,8 s / 10,4 s | 1 956 | 7 | 22/30 | 13/21 |

(« Citent » : réponses qui citent une source valide ; « Fait cité » :
réponses justes dont une citation désigne le passage qui porte le fait.
Aucune citation invalide nulle part. La vérification de couverture est
d'accord avec la vérification par mots-clés 21 à 26 fois sur 23 à 30.)

Ce que ça dit :

- **`relevant` est le bon défaut** : `all` répond à tout, donc aussi faux
  (3 fausses au lieu de 1) et dit moins souvent qu'il n'y a pas de réponse
  (3 sur 6 au lieu de 6 avec le 2B) ; il récite aussi de mémoire (1 à 2
  réponses justes sans source).
- **`answer.deadline = 10 s` est le bon défaut pour le 2B** : sans borne,
  le premier token met deux fois plus longtemps (17,8 s au lieu de 8,4 s
  médians, 25 s au lieu de 11 s au 90e centile) pour **une** réponse juste
  de plus. Pour le 0.8B la borne ne change presque rien : il lit 130
  tokens/s, 10 s couvrent déjà les ~4 passages pertinents.
- **2B ou 0.8B** : autant de réponses justes, le même temps au premier token
  (la borne de lecture le fixe ; le 0.8B y fait entrer deux fois plus de
  passages). Le **2B est plus honnête** (dit « pas de réponse » 6 fois sur 6,
  le 0.8B 4 : il a répondu une fois de mémoire et une fois faux sur une
  question multi-sauts) et **cite mieux** (15 réponses citées sur 23 contre
  13, le bon passage 13 fois contre 11). Conseil pour l'exemple de config :
  le 2B ; le 0.8B pour une machine encore plus lente.
- Biais connus : la première question de `all@10s` du 0.8B n'avait pas
  encore de vitesse mesurée (pas de borne : 41,8 s) ; les trois dernières
  questions du 0.8B ont tourné pendant la suite de tests Go (temps un peu
  gonflés). Ni l'un ni l'autre ne change les conclusions.

La **reformulation** de la requête (§ 6) est venue après mesure, en repli
(plus bas). L'outil MCP `answer` est venu au bloc 6.

**Après décision (2026-12-07), mode simple sans borne de temps** : comme le
mode avancé, la recherche simple va au bout par défaut — `read.deadline`,
`rank.deadline` et `answer.deadline` valent 0 (aucune borne) et restent
réglables. Toutes les pages sont attendues, tous les passages affinés, et le
générateur lit tout ce que son contexte tient. L'utilisateur arrête quand il
veut : « arrêter et répondre » (« arrêter la lecture » sans réponse
demandée) pendant la lecture et le classement, `POST /api/runs/{id}/conclude`,
le premier Ctrl+C de `search`/`ask`, `minutes` pour les outils MCP `search`
et `answer` (un client MCP n'a pas de bouton). La recherche s'arrête alors,
**garde les pages déjà lues** et leurs passages, classés aussi loin que
l'affinage est allé (le reste dans l'ordre BM25), et la réponse s'écrit
avec. Le temps n'est plus borné mais il est **annoncé** : les pages encore
en lecture sont affichées, et l'événement `budget` porte la vitesse de
lecture mesurée du générateur dès qu'elle est connue (« le modèle lit les
sources… environ N s »), avec ou sans borne ; l'échauffement la mesure au
démarrage pour tout serveur local.

Vérifié en vrai (2B et reranker Q4_K_M sur CPU) :

- « how tall is the eiffel tower », sans arrêt : bouton visible pendant la
  lecture puis le classement, disparu une fois le classement final ; tous
  les passages affinés, « environ 129 s » de lecture annoncés, premier mot
  à 154 s, fin à 218 s, réponse juste (330 m). Limite du 2B : avec 25
  sources dans le prompt il les cite toutes, [1]…[25], à chaque phrase.
- « who designed the eiffel tower », arrêt demandé pendant l'affinage :
  `pages.done` (7 pages lues), `run.concluding`, classement final avec 17
  passages affinés sur 119 (102 laissés dans l'ordre BM25), réponse écrite
  sur les 17 jugés pertinents (3 178 tokens à 73 tokens/s, « environ 44 s »
  annoncés), fin à 80 s.

**Reformulation mesurée (2026-12-07)**, `bapsearch eval reformulate` : pour
chacune des 32 questions, la recherche telle que tapée part pendant que le
générateur écrit, en JSON, le besoin et 1 à 3 requêtes (dans la langue de
la question, demandé explicitement) ; ces requêtes sont cherchées, puis on
lit 8 pages par variante et on compte celles qui contiennent la réponse
attendue (30 questions qui en ont une). Variantes : brute ; reformulée
(les requêtes fusionnées par rang réciproque) ; les deux fusionnées ; les
deux lues (pages brutes + pages reformulées absentes des brutes) ; et le
témoin, autant de pages brutes que cette dernière en lit.

| variante | pages lues | pages réponse | questions avec ≥ 1 |
|---|---|---|---|
| *run 1 : google cse disponible* | | | |
| brute | 232 | 124 | 28/30 |
| reformulée | 240 | 125 | 27/30 |
| brute + reformulée fusionnées | 240 | 119 | 27/30 |
| les deux lues | 414 | 211 | 30/30 |
| *run 2 : google cse suspendu par SearXNG (trop de requêtes), bing muet* | | | |
| brute | 221 | 66 | 20/30 |
| reformulée | 232 | 76 | 22/30 |
| brute + reformulée fusionnées | 232 | 81 | 24/30 |
| les deux lues | 430 | 129 | 26/30 |
| témoin : autant de pages brutes | 409 | 114 | 21/30 |

- **Quand le moteur fort répond (run 1), la reformulation n'apporte rien** à
  pages lues égales (125 contre 124 ; fusionnée, 119). Lire les deux
  donne 211 pages réponse et 30/30 questions, mais en lisant 78 % de pages
  en plus (le témoin manquait à ce run).
- **Quand il est suspendu (run 2), elle aide** : mwmbl et fynd répondent
  n'importe quoi aux questions françaises en phrase (« mon-adresse-ip.net »
  pour la capitale de l'Australie) et bien mieux à des mots-clés ; fusionnée
  81 contre 66 pages réponse, 24 contre 20 questions ; lue en plus, 129
  contre 114 pour le témoin à pages égales, 26 contre 21 questions.
- **Coût** : le générateur (2B, CPU) met 6,7 à 6,9 s médians (p90 9 à 10 s) ;
  les résultats reformulés arrivent vers 8 s après la question contre
  0,6 à 0,8 s pour les bruts. Et **chaque question coûte jusqu'à 4
  recherches** : c'est ce volume (essai + run 1, environ 250 recherches)
  qui a fait suspendre google cse — la reformulation use plus vite le seul
  moteur fort.
- Limite du 2B : malgré la consigne, il écrit en anglais les requêtes de
  12 des 18 questions françaises répondables (et même le besoin) ; au run 1
  cela coûte les « comment faire » français (14 pages réponse → 1).
- Le décompte par mots-clés de la réponse attendue reste une approximation
  de « page utile ».

**Après décision (2026-12-07), reformulation en repli** (`search.reformulate
= "fallback"`, défaut ; `"off"` jamais) : la recherche simple part toujours
avec la question telle que tapée, sans attendre le générateur. Seulement
quand elle ne laisse **rien pour répondre** — le modèle de décision a jugé
des passages et n'en garde aucun (`no_relevant`), aucune page n'a pu être
lue (`no_passage`), ou tous les moteurs ont échoué (`failed`) — le
générateur écrit 1 à 3 autres requêtes (`agent.Reformulate`, que
`eval reformulate` mesure désormais aussi), cherchées l'une après l'autre
(les moteurs limitent les rafales) et fusionnées par rang réciproque. Une
seconde recherche lit alors `read.sources` pages **pas encore lues** et
classe leurs passages **contre la question**, pas contre les nouveaux mots.
Ses passages et ses résultats passent devant ceux de la première. Événements `search.reformulating` (la raison) puis
`search.reformulated` (les requêtes, ou pourquoi aucune) ; l'UI dit
« Rien de pertinent avec la question telle quelle : nouvelle recherche avec
« … » », la CLI et l'outil MCP `search` les reprennent. Sans modèle de
décision, rien ne dit que les passages sont hors sujet : pas de repli. Un
arrêt demandé (« arrêter et répondre ») ne relance rien. Coût : un appel au
générateur (~7 s sur CPU avec le 2B) et 1 à 3 recherches, seulement quand
la première n'a rien donné.

Vérifié en vrai (2B et reranker Q4_K_M sur CPU, google cse toujours
suspendu) : « quelle est la capitale de l'australie » en français — mwmbl et
fynd rendent des hôtels à Rabat et des îles grecques, les 30 passages sont
tous rejetés (meilleur score -2,35) ; repli à 19,9 s, trois requêtes
écrites en 8,4 s (en anglais malgré la consigne : limite du 2B), 174
résultats fusionnés, 8 pages nouvelles lues, meilleur passage worldatlas
« What is the capital of Australia » (5,45) puis Wikipedia ; fin à 96 s.
L'UI rejouée depuis l'historique montre la phrase de repli et les résultats
de la seconde recherche en tête.

### Bloc 5 — interface web, historique, feedback : fait (commit `ce0029a`)

- **Svelte 5** (runes) dans `web/`, compilé par Vite dans `internal/ui/dist`,
  versionné et **embarqué** (`go:embed`) : le binaire se construit sans Node.
  `make ui` le reconstruit, `make ui-test` teste le rendu.
- **Un seul flux par run** : un `EventSource` sur
  `/api/runs/{id}/events`, repris par `Last-Event-ID` ; aucun polling. Les
  résultats s'affichent dès le premier moteur, puis les pages lues ou en
  échec, les passages classés, la réponse en direct avec ses `[n]` reliés
  aux sources (un clic fait défiler jusqu'à la source), le détail (budget,
  temps de chaque étape). Route `#/run/<id>` : un run se rouvre et se
  partage.
- **Rendu sûr par construction** : tout le texte est échappé, puis les
  quelques formats reconnus (gras, code, listes, liens http(s)) sont ajoutés ;
  une citation devient un lien seulement si elle désigne une source. CSP
  stricte sur la page (`default-src 'self'`, aucun script en ligne),
  `Referrer-Policy: no-referrer`, `nosniff`.
- **Historique** : `GET /api/runs?after=<id>`, du plus récent au plus ancien,
  pagination par (date, id) sans trou ni doublon même à la milliseconde.
- **Feedback** : `POST /api/runs/{id}/feedback` sur la réponse, une page, un
  passage, ou l'ouverture d'une page (signal implicite) ; valeur 1, -1 ou 0
  (un second clic retire). Table `feedback`, envoyé en `keepalive` (survit à
  la fermeture de l'onglet).
- Quand la réponse est partielle ou absente, l'UI **propose le mode
  avancé** (bloc 6) sur la même question.

Validé en rejouant un run journalisé dans le navigateur : un seul
`EventSource`, aucune requête périodique, feedback enregistré et relu.
Reste à faire : une recherche en direct avec les modèles depuis l'UI (le CPU
servait aux mesures du bloc 4).

### Bloc 6 — mode avancé, MCP `answer` et `deep_research` : fait (commit `f54685a`)

- **`internal/research`** : le générateur **planifie** (JSON contraint :
  sous-questions, chacune avec sa requête) ; les sous-recherches tournent en
  parallèle, chacune classée **pour sa sous-question** (`SearchInput.Need`),
  pas pour la question entière ; le modèle de décision tranche pour chacune
  (répondue, en partie, sans réponse) ; celles sans réponse sont
  **reformulées** (JSON : de nouvelles requêtes, jamais une déjà essayée) et
  repartent au tour suivant. Arrêt : tout est couvert, plus aucune requête
  nouvelle, ou l'utilisateur demande de conclure ; **aucune borne par
  défaut** (`research.rounds`, `research.deadline`,
  `research.answer_deadline` à 0 : on va au bout de la question), la raison
  est publiée. Les passages sont ensuite **fusionnés** (pertinents,
  puis non jugés, puis rejetés, à tour de rôle entre sous-questions) et
  l'agent du bloc 4 écrit **une** réponse citée, avec en consigne les points
  à couvrir.
- `research.parallel = 0` : autant de sous-recherches à la fois que le
  modèle de décision en score à la fois (mesuré à l'échauffement, bloc 3).
- Plan impossible (modèle muet, JSON invalide) : la question elle-même
  devient l'unique sous-question, et `plan.subquestions` le dit.
- Événements `plan.subquestions`, `subquestion.updated`, `research.round`,
  `research.done` ; ceux de chaque sous-recherche sont journalisés en
  `sub.<type>` (le dataset du bloc 8 les rattache à leur sous-question).
- Accès : `POST /api/research`, `bapsearch research`, la vue de l'UI, et
  les outils MCP **`answer`** (réponse citée, sources numérotées) et
  **`deep_research`** (le mode avancé, avec des notifications de progression
  MCP pendant qu'il travaille).

Testé contre de faux modèles. Reste à faire : le mesurer sur les questions
difficiles du jeu d'évaluation (multi-sauts, comparaisons) avec les vrais
modèles, et en régler les bornes (À trancher n° 20).

**Validé en direct (2026-12-06, 2B + reranker Q4_K_M)** : `bapsearch research`
« capitale de l'Australie » → réponse citée juste en 36 s. Mais « profession
du père de l'auteur de Germinal » → **réponse fausse** (« un mineur »). Causes
lues dans le journal : la sous-question « profession du père de l'auteur de
Germinal » gardait la référence non résolue, donc le reranker jugeait non
pertinents les passages sur le père de Zola (« son père, ingénieur de
profession » à −3,25) et pertinents des passages du roman (faux positifs à
logit ≥ 0) ; à 50 tok/s, `answer.deadline` ne laissait lire que 2 sources.
Corrigé ensuite :

- **Sous-questions dépendantes** : le plan donne `after` (les sous-questions
  dont la réponse est nécessaire) ; une telle sous-question **attend**
  (`waiting`), puis le générateur la **réécrit** avec la réponse lue dans le
  meilleur passage de chacune (`subquestion.resolved` : `known`, question et
  requête réécrites, passages lus). Rien de trouvé ou générateur en échec :
  cherchée telle que planifiée. `research.rounds` borne désormais les
  recherches **d'une** sous-question (une chaîne prend autant de tours que
  de maillons).
- **Le meilleur passage de chaque sous-question** est lu par la synthèse même
  au-delà d'`answer.deadline` (`engine.Found.Keep`, `budget.over_time`,
  `research.done.kept`).
- Relancé : plan en 2 sous-questions (la 2e après la 1re), réponse **juste**
  (« son père était un ingénieur [2] », couverture « yes », 34 s de recherche
  + 11 s de réponse). Mais le 2B avait gardé la référence en réécrivant (la
  requête anglaise a trouvé la page par chance) : la réécriture demande
  maintenant d'abord la réponse (`known`), puis la question. Ce dernier
  réglage n'est pas encore mesuré en direct.
- Relancé une 3e fois : le 2B **n'a pas marqué** la dépendance (`after` vide,
  deux sous-questions en parallèle) → réponse fausse (« un Italien »), et la
  couverture a dit « yes ». **Tranché (2026-12-07)** : la capacité du modèle
  n'est pas notre problème — le générateur est le choix de l'utilisateur (le
  2B n'est qu'un exemple de config) ; le mécanisme de dépendances reste,
  générique.

**Après validation (2026-12-07)** :

- **Aucune limite par défaut** : `research.rounds = 0` (pas de borne au
  nombre de recherches d'une sous-question), `research.deadline = "0s"`, et
  la synthèse lit tout ce que le contexte tient (`research.answer_deadline =
  "0s"`, son propre réglage, distinct d'`answer.deadline`). Chacune reste
  réglable.
- **« Arrêter et répondre »** : `POST /api/runs/{id}/conclude` (et le bouton
  de l'UI pendant la recherche, le premier Ctrl+C de `bapsearch research`,
  le second annule) publie `run.concluding` et termine le contexte de
  collecte du run (`runs.Gathering`, cause `runs.ErrConcluded`) : la
  recherche s'arrête, garde ce qu'elle a trouvé (y compris les passages déjà
  classés d'une sous-recherche interrompue) et la synthèse s'écrit ;
  `research.done.stopped = "asked"`. Le moment où l'utilisateur juge en
  avoir assez est journalisé : un signal pour le modèle de décision.
- MCP `deep_research` : champ optionnel `minutes` (conclure après ce temps),
  aucun par défaut — un client MCP n'a pas de bouton.

Le mode simple a aussi été validé en direct dans l'UI (bloc 5) : « hauteur de
la tour Eiffel » → réponse citée en 21,9 s (premier mot à 10,0 s), couverture
vérifiée, feedback enregistré ; sans passage pertinent, l'UI dit « pas de
réponse » et propose le mode avancé ; une citation invalide est signalée.

### Bloc 7 — connexion, déploiement : fait (commit `4176f4b`)

- **Deux installations**, décrites dans `docs/deploy.md` : personnelle
  (écoute sur 127.0.0.1 par défaut, accès par Tailscale ou WireGuard, pas de
  compte) ou exposée (Caddy + Authelia).
- bapsearch ne crée ni ne vérifie de mots de passe : derrière le proxy, il
  croit l'en-tête `Remote-User` **seulement** s'il vient d'une adresse de
  `server.trusted_proxies`, jugée sur la connexion TCP (jamais
  `X-Forwarded-For`) ; toute autre requête reçoit 401. Les runs
  appartiennent à leur utilisateur (`runs.user`, schéma 3) et l'historique ne
  montre que les siens.
- **MCP** : jeton `server.mcp_token` (comparaison en temps constant) ; sans
  jeton, `/mcp` ne répond qu'en local. Caddy retire les en-têtes `Remote-*`
  entrants, et `/mcp` passe à côté d'Authelia (le jeton suffit).
- `deploy/compose.yaml` : Caddy, Authelia 4.39, bapsearch (image distroless
  non-root, sans port publié), SearXNG épinglé, générateur et reranker
  llama.cpp sur un réseau `models` interne (sans accès à Internet).

**Validé en vrai** (Caddy et Authelia dans Docker, bapsearch sur l'hôte) :
pages et API renvoient vers la connexion, y compris avec un `Remote-User`
forgé ; mauvais mot de passe refusé ; une fois connecté, pages, API et flux
SSE passent par Caddy (`flush_interval -1`) ; un run lancé par alice lui
appartient même avec `Remote-User: bob` forgé ; MCP 401 sans jeton, initialisé
avec. Pas encore fait : construire l'image (`docker compose build`) et
lancer la pile complète avec les modèles.

### Bloc 8 — images, export du dataset : fait (commit `464c1b6`)

- **Images** : l'image d'une page (og:image…) est résolue par rapport à
  l'URL de la page, http(s) seulement ; l'UI les montre en carrousel au-dessus
  des résultats, relayées par bapsearch depuis le 2026-12-07 (n° 21, plus
  bas).
- **`bapsearch export-dataset [-labeled] [-o fichier]`** : une ligne JSON par
  (besoin, passage) lu — question, besoin (la sous-question en mode avancé),
  texte, tokens, rang et classeur, scores par classeur, décision, numéro de
  source s'il a été donné au générateur, cité ou non, page ouverte, feedback
  sur le passage, la page et la réponse, couverture, et le **label** (1, 0,
  ou null sans avis). Tout reste sur la machine ; c'est la matière du futur
  modèle de décision maison (§ 10).

Validé sur les données réelles : 4 runs, 569 passages, 1 labellisé (utile),
8 donnés au générateur, 1 cité ; le passage labellisé porte son score de
rerank (8,30), « pertinent », source 1, cité, feedback +1 sur la réponse,
couverture « yes ».

**Après décision (2026-12-07), images relayées** : `GET /api/image?url=`
télécharge l'image pour le navigateur, qui ne contacte plus aucun autre site
(les sites ne voient plus l'adresse du lecteur) ; la politique de l'UI passe
à `img-src 'self' data:`. Le type est reconnu sur le contenu, pas sur
l'en-tête, et seuls les formats matriciels passent (png, jpeg, gif, webp,
bmp, ico, avif : **pas de SVG**, qui porte des scripts) ; la réponse porte
`nosniff`, `default-src 'none'; sandbox` et un cache privé d'un jour.
L'attente de la réponse et de ses premiers octets est bornée par
`read.deadline` (504 au-delà) ; le reste arrive en flux, sans limite de
taille, comme une image chargée par le navigateur.

Ce relais aurait permis au navigateur de faire atteindre à bapsearch les
services d'à côté (Authelia, llama.cpp, l'adresse de métadonnées d'un
cloud), ce que `read_page` en MCP pouvait déjà : **le fetcher refuse
désormais la machine elle-même et les réseaux privés** (boucle locale,
10/8, 172.16/12, 192.168/16, fc00::/7, lien local dont 169.254.169.254,
100.64/10, adresses réservées ; IPv4 dans IPv6 compris), vérifiés sur
l'adresse réellement connectée, après DNS (un nom public qui résout vers une
adresse privée est refusé aussi), et sur l'URL et chaque redirection.
Échec `private` (403 pour une image). Le proxy HTTP de l'environnement est
contacté quelle que soit son adresse (le choisir est la décision de
l'exploitant ; les noms sont alors les siens à résoudre).
`read.allow_private = true` lève le garde-fou, pour lire un intranet.
Vérifié en vrai : 21 images sur 22 relayées sur « tour eiffel » (la 22e
refusée par son site, cachée), 403 sur 127.0.0.1, localhost et
169.254.169.254, 415 sur un SVG, 400 sur `javascript:`.

### Bloc 9 — Claude et Gemini comme générateur : livré (testé contre de faux serveurs)

- **`provider = "anthropic"`** (`internal/llm/anthropic`) : Messages API par
  le **SDK Go officiel** (v2.18.0) — texte en streaming (la réflexion, si le
  modèle en renvoie, arrive comme `Reasoning`), consignes système, réponse
  contrainte par un schéma JSON (`output_config.format`) ; contexte et
  limite de sortie lus dans l'**API Models** (`max_input_tokens`,
  `max_tokens`) ; comptes **exacts** par `count_tokens` ; compteur de texte
  calibré (un échantillon compté exactement, puis l'usage de chaque réponse,
  le rapport le plus haut). `max_tokens` est obligatoire : le plafond de
  l'appelant dans la limite du modèle, sinon la limite elle-même — tirée du
  modèle, pas d'une constante. Pas de `temperature` (refusée par les
  modèles actuels). `extra_body` s'ajoute clé par clé (par exemple
  `output_config = { effort = "low" }`) sans jamais écraser ce que
  bapsearch envoie. « prompt is too long » devient un dépassement de contexte
  typé ; un refus du modèle, une erreur qui donne sa catégorie. Clé :
  `api_key`, sinon `ANTHROPIC_API_KEY` ou `ant auth login`. Il ne peut pas
  juger (pas de probabilités de tokens) : `rank.refine = "judge"` est
  refusé à la lecture de la config.
- **`provider = "gemini"`** (`internal/llm/gemini`) : génération par son
  endpoint OpenAI-compatible (l'adaptateur openai : streaming, schéma JSON,
  juge) ; l'**API native** donne le contexte et la limite de sortie
  (`models.get` : `inputTokenLimit`, `outputTokenLimit`) et les comptes
  exacts (`countTokens`, avec repli sur l'estimation si elle refuse).
- Le **scorer reste local** (rerank OpenAI-compatible) : les décisions ne
  quittent pas la machine ; seuls partent la question, les passages donnés à
  la réponse, et les prompts du plan, des reformulations et de la
  couverture.
- **Pas validé contre les vrais services** : aucun appel réel (chacun coûte,
  et aucune clé n'a été utilisée). À faire avec une clé : `bapsearch check`,
  puis `bapsearch ask`.
- Effets de bord : le SDK Anthropic exige le SDK MCP ≥ v1.3 → passé de v0.8.0
  à v1.3.1 (tests MCP verts) ; binaire +6,6 Mo (23,3 → 29,9 Mo, strippé).
- Limites vues en route : `answer.deadline` n'a pas d'effet (une API
  distante ne publie pas sa vitesse de lecture : seul le contexte borne le
  prompt) ; avec 1 M tokens de contexte, `answer.passages = "all"` peut
  envoyer un prompt énorme (coût) — `relevant`, le défaut, le garde petit ;
  Claude Opus 5.5 réfléchit toujours (adaptatif), l'effort se règle par
  `extra_body`.

### À trancher — récapitulatif des choix ouverts

Tous tranchés au 2026-12-07 (le n° 18 reste par nature le choix de
l'utilisateur) ; chacun se change dans la config sans toucher au code. Les
mesures sont dans les sections des blocs.

| # | Choix | Défaut actuel | Alternatives | Ce qui joue |
|---|---|---|---|---|
| 1 | ~~Échéance de lecture `read.deadline`~~ | **tranché (2026-12-07) : aucune** (0), comme `rank.deadline` et `answer.deadline` (n° 9, 17) ; « arrêter et répondre » pendant la lecture et le classement | 3 s (72 % des pages), 4 s, 5 s (78 %) | aller au bout de la question ; le temps est annoncé (pages en lecture, temps de lecture du générateur) |
| 2 | ~~Extracteur `read.extractor`~~ | **figé (2026-12-07) : trafilatura** | trafilatura-recall | +1 page utile sur 73 contre +22 % de bruit |
| 3 | ~~yandex dans les moteurs par défaut~~ | **tranché : retiré** (2026-12-07) | l'ajouter dans `search.engines` | il reste google cse comme seul moteur fort : quand il est limité, mwmbl, fynd et bing seuls ; duckduckgo toujours bloqué par captcha d'ici, brave répond de nouveau mais limite les rafales |
| 4 | ~~Wikipedia / Wikidata~~ | **tranché : optionnels**, documentés (`SEARXNG_CONTACT_URL`, README, `.env.example`) | un onboarding au premier lancement (n° 27) | à l'utilisateur de donner son contact |
| 5 | ~~Début de la lecture `read.start`~~ | **figé (2026-12-07) : majority** | first, all | quelques centaines de ms contre des pages parasites |
| 6 | ~~Poids des moteurs `search.weights`~~ | **figé : mwmbl, fynd, bing à 0,5** | poids égaux, poids mesurés | +59 % de pages utiles à 4 pages lues |
| 7 | ~~Classeur sans modèle `rank.cheap`~~ | **figé : bm25** | bm25-trunc5 | trunc5 +2 hit@1 mais recule une question multi-sauts |
| 8 | ~~Modèle de décision conseillé (exemple de config)~~ | **figé : bge-reranker-v2-m3 Q4_K_M** | FP16 (GPU), Q8_0 (plus lent sur CPU) | 2× plus rapide que FP16 sur CPU, MRR 0,92 contre 0,94 ; le choix reste à l'utilisateur |
| 9 | ~~Temps d'affinage après la dernière page `rank.deadline`~~ | **tranché : aucun** (0) : tous les passages sont affinés, sauf arrêt demandé | 2 s, 4 s | sur CPU, environ 350 ms par passage (Q4_K_M) |
| 10 | ~~Affinage par le juge (`rank.refine = "judge"`)~~ | **figé : jamais par défaut** | le proposer sans reranker | sur CPU 5 à 10× plus lent que le reranker et moins bon : BM25 seul vaut mieux |
| 11 | ~~Seuil de décision du reranker~~ | **figé : logit ≥ 0** (llama.cpp) | 0,5 pour un serveur qui renvoie des probabilités | seul llama.cpp vérifié |
| 12 | ~~Passages de la réponse `answer.passages`~~ | **figé : relevant** | unrejected, all | mesuré : `all` +2 fausses, dit deux fois moins « pas de réponse », +1 juste |
| 13 | ~~Réserve pour la réponse~~ | **figé (2026-12-07) : la part d'une page** (contexte ÷ `read.sources`) | — | réponses longues coupées (`finish length`) si trop petite |
| 14 | ~~Vérification de couverture `answer.coverage`~~ | **tranché (2026-12-07) : gardée** (generator) | off | un appel court de plus après la réponse |
| 15 | ~~Reformulation de la requête (mode simple)~~ | **tranché (2026-12-07) : en repli** (`search.reformulate = "fallback"`) : seulement quand la recherche brute ne laisse rien pour répondre, puis une seconde lecture de pages nouvelles | toujours ; jamais (`"off"`) ; laissée au mode avancé | **mesuré (bloc 4)** : rien à pages égales quand google cse répond, +23 % de pages réponse quand il est suspendu ; ~7 s de générateur sur CPU et jusqu'à 4× plus de recherches, qui font suspendre google cse |
| 16 | ~~Limites par défaut du MCP~~ | **figé (2026-12-07) : passages affinés, sinon un par page lue** | — | taille de ce que reçoit le client MCP |
| 17 | ~~Temps de lecture du prompt `answer.deadline`~~ | **tranché (2026-12-07) : aucun** (0, le contexte seul), temps de lecture annoncé | 5 s, 10 s, 20 s | mesuré avec le 2B : 0 double le premier token (17,8 s au lieu de 8,4 s médians) pour +1 juste sur 24 |
| 18 | Générateur de l'exemple de config | Qwen3.5-2B | Qwen3.5-0.8B, Claude, Gemini, autres | **le choix appartient à l'utilisateur** ; ses limites (plan multi-sauts) ne se contournent pas dans le code. Mesuré : le 2B dit mieux « pas de réponse » que le 0.8B (6/6 contre 4/6) et cite mieux |
| 19 | ~~Taille des passages au niveau 0~~ | **figé (2026-12-07) : contexte ÷ `read.sources`** (2 048 tokens ici) | la dériver aussi de la vitesse de lecture | un passage de 2 048 tokens = 49 s de lecture pour le 2B ici |
| 20 | ~~Bornes du mode avancé `research.*`~~ | **tranché : aucune** (0), parallèle mesuré ; « arrêter et répondre » à la demande | des bornes dans la config ; les changer pendant un run | aller au bout de la question |
| 21 | ~~Images des résultats~~ | **tranché (2026-12-07) : relayées par bapsearch** (`GET /api/image`, formats matriciels seulement), UI en `img-src 'self' data:` | pas d'images | les sites ne voient plus l'adresse du lecteur ; le fetcher refuse désormais les adresses privées (`read.allow_private`) |
| 22 | ~~Proxy d'authentification d'exemple~~ | **tranché (2026-12-07) : Caddy + Authelia** | Authentik, oauth2-proxy, Tailscale seul | tout proxy qui pose un en-tête d'utilisateur convient ; un seul documenté en détail |
| 23 | ~~Adaptateur Anthropic~~ | **tranché (2026-12-07) : SDK Go officiel gardé** | HTTP direct (~250 lignes) | suit l'API (version, connexion `ant`, reprises) contre +6,6 Mo et le SDK MCP imposé en v1.3 |
| 24 | ~~Effort de Claude~~ | **tranché : celui du modèle**, réglable par l'utilisateur (`extra_body = { output_config = { effort = "low" } }`) | — | le modèle et ses réglages sont le choix de l'utilisateur |
| 25 | ~~Cache de prompt Anthropic~~ | **tranché : aucun** | `cache_control` sur le début fixe | ~1 000 tokens, près du minimum cachable : gain faible pour du code en plus |
| 26 | ~~Refus de Claude (`stop_reason: refusal`)~~ | **tranché : erreur, avec sa catégorie** ; pas de repli côté serveur (`fallbacks`, en bêta) | — | un échec franc ; changer de modèle reste le choix de l'utilisateur |
| 27 | ~~Onboarding au premier lancement~~ | **tranché pour l'instant : la doc seule** (README, `bapsearch.example.toml`, `.env.example`) | un assistant dans l'UI : modèles, moteurs mesurés depuis le réseau, URL de contact Wikipedia | à reprendre si la mise en route pose problème |
| 28 | ~~Changer les bornes pendant un run~~ | **tranché (2026-12-07) : non**, le bouton « arrêter et répondre » suffit | des réglages modifiables depuis la vue du run | sans borne par défaut, le seul besoin est d'arrêter |
| 29 | ~~Arrêt demandé sans passage jugé pertinent~~ | **tranché (2026-12-07) : « pas de réponse »**, avec le passage le plus proche, comme en mode `relevant` | répondre quand même avec les meilleurs passages non jugés | mieux dit que deviné, même quand l'utilisateur arrête |
