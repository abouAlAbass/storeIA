
## Prompt 4 — Corriger les 17 violations RTL du Dashboard et compiler le bundle `dist/` `[MAJEUR]`

```text
```

---

## Prompt 5 — Corriger les bugs de câblage Backend (`order.created`, `applyStoreDefaults`, `CloudflarePurger`, GSheets/FX) `[MAJEUR]`

```text
(1) Supprime l'insertion orpheline de `order.created` dans `internal/api/public_orders.go` (ou enregistre un handler dédié dans `cmd/server/main.go`) afin qu'aucun événement ne passe en statut `dead`. (2) Dans `internal/storefront/handler.go`, fusionne `applyStoreDefaults` avant `sdui.Validate` (via un décodage JSON brut sans défauts forcés) pour que `default_locale`, `currency` et `brand_primary` de la table `stores` s'appliquent. (3) Câble `storage.CloudflarePurger` sur `PublishCurrentPage` et ajoute les champs `gsheets_*`, `ads_currency` et `ads_fx_rate_dzd` dans `GetStoreIntegrations` / `UpdateStoreIntegrations` (`internal/api/dashboard.go`).
```

---

## Prompt 6 — Synchroniser `sqlc`, traiter les erreurs ignorées (`_ =`) et activer `go test -race` en CI `[MOYEN]`

```text
Installe `sqlc`, exécute `sqlc generate` pour générer `internal/db/sqlc/` (ou aligne `AGENTS.md` / `Makefile` si le choix est `pgx` pur), remplace les `_ =` critiques en production (`dashboard.go:149,714`, `public_orders.go:1078,1084`, `outbox.go:391,420`) par un logging structuré `slog` ou un retour d'erreur explicite, et vérifie `go test -race ./...` dans un environnement avec CGO activé (ex. Linux/Docker CI).
```
