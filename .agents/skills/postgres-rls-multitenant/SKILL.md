---
name: postgres-rls-multitenant
description: >-
  Règles strictes PostgreSQL multi-tenant avec Row Level Security (RLS),
  chiffrement des secrets et outbox. À activer pour toute migration SQL,
  requête sqlc ou middleware d'accès base de données.
---

# PostgreSQL RLS Multi-Tenant

## Quand l'activer
Toute écriture de migration SQL, requête `sqlc` ou middleware d'accès base de données.

## Règles strictes

1. **Clé de tenant obligatoire** : Chaque table métier doit inclure `tenant_id UUID NOT NULL` et un index composite commençant par `tenant_id`.
2. **Row Level Security forcée** : Chaque nouvelle table métier doit activer `ENABLE ROW LEVEL SECURITY` et `FORCE ROW LEVEL SECURITY` avec une policy basée sur `current_setting('app.current_tenant_id', true)::uuid`.
3. **Isolation par transaction** : Ne jamais exécuter de requête métier sans passer par le helper de transaction qui exécute `SET LOCAL app.current_tenant_id = $1`.
4. **Chiffrement des clés API tierces** : Les clés API tierces (Meta, TikTok, Yalidine) doivent toujours être stockées chiffrées (`AES-256-GCM`) et ne jamais être renvoyées en clair dans les réponses JSON du Dashboard.
5. **Workers Outbox idempotents** : Les workers `outbox_events` doivent utiliser `SELECT ... FOR UPDATE SKIP LOCKED` avec une `idempotency_key` unique.
