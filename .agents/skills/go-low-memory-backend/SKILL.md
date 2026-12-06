---
name: go-low-memory-backend
description: >-
  Règles strictes Go basse consommation mémoire. À activer pour toute création
  ou modification de code Go dans cmd/ et internal/.
---

# Go Low-Memory Backend

## Quand l'activer
Toute création ou modification de code Go dans `cmd/` et `internal/`.

## Règles strictes

1. **Stack minimale autorisée** : Utiliser uniquement la bibliothèque standard Go + `go-chi/chi/v5` + `jackc/pgx/v5` + `sqlc`. Ne jamais introduire Fiber, Gin, GORM ou un ORM.
2. **Zéro allocation inutile en SSR public** : Éviter les allocations superflues dans les handlers SSR publics ; utiliser `sync.Pool` ou le streaming direct `templ.Render(ctx, w)`.
3. **Appels externes sécurisés et asynchrones** : Tous les appels externes (Meta, TikTok, Yalidine, Gemini, Cloudflare) doivent avoir un `context.WithTimeout` explicite et passer par la table `outbox_events` s'ils sont déclenchés par une commande client.
4. **Ressources bornées** : Toujours borner la taille des caches mémoire (ex. LRU max 25 Mo) et du pool `pgx` (max 20 connexions).
5. **Erreurs et logs structurés** : Structurer les erreurs proprement avec `fmt.Errorf("...: %w", err)` et logger en JSON structuré via `log/slog`.
