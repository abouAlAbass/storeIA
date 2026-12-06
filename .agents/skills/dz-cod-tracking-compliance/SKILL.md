---
name: dz-cod-tracking-compliance
description: >-
  Règles strictes pour le formulaire COD Algérie, les wilayas/communes,
  Meta CAPI, TikTok Events API et Yalidine. À activer pour tout travail sur
  ces intégrations ou la protection anti-abus COD.
---

# DZ COD & Tracking Compliance

## Quand l'activer
Tout travail sur le formulaire COD, les wilayas/communes, Meta CAPI, TikTok Events API ou Yalidine.

## Règles strictes

1. **Validation téléphone algérien** : Normaliser (`+213`, `00213`, espaces), puis valider avec `^0[567][0-9]{8}$` et rejeter les séquences répétitives.
2. **Hashage SHA-256 des téléphones** :
   - **Meta CAPI** : format E.164 sans `+` (ex. `213550123456`).
   - **TikTok Events API** : format E.164 avec `+` (ex. `+213550123456`).
3. **Déduplication `event_id`** : Ne jamais générer d'`event_id` dans le HTML SSR mis en cache sur Cloudflare. Utiliser le `event_id` envoyé par le client (`crypto.randomUUID()`).
4. **Anti-abus compatible CGNAT** : Ne jamais bloquer une IP seule de manière agressive (CGNAT Mobilis/Djezzy/Ooredoo) ; toujours combiner avec le rate-limit par numéro de téléphone normalisé + honeypot + Turnstile.
