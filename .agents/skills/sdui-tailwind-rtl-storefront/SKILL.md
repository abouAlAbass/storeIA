---
name: sdui-tailwind-rtl-storefront
description: >-
  Règles strictes pour le Storefront SDUI, templ, Tailwind RTL et JS léger.
  À activer pour toute création ou modification de composant templ, de schéma
  SDUI (internal/sdui/) ou de CSS Storefront.
---

# SDUI Tailwind RTL Storefront

## Quand l'activer
Toute création ou modification de composant `templ`, de schéma SDUI (`internal/sdui/`) ou de CSS Storefront.

## Règles strictes

1. **Propriétés logiques Tailwind uniquement (RTL)** : Interdiction absolue des classes Tailwind physiques : `ml-*`, `mr-*`, `pl-*`, `pr-*`, `left-*`, `right-*`, `text-left`, `text-right`, `rounded-l-*`, `rounded-r-*`. Utiliser exclusivement les propriétés logiques : `ms-*`, `me-*`, `ps-*`, `pe-*`, `start-*`, `end-*`, `text-start`, `text-end`, `rounded-s-*`, `rounded-e-*`.
2. **Prix et téléphones en LTR** : Encapsuler systématiquement les prix DZD et les champs téléphone avec `dir="ltr" class="tabular-nums"`.
3. **Sécurité XSS dans templ** : Ne jamais injecter de HTML brut généré par l'IA dans `templ` (utiliser uniquement l'échappement natif de `templ`).
4. **Thématisation par variables CSS** : Les couleurs dynamiques passent uniquement par des variables CSS (`--brand-primary`, `--brand-on-primary`, `--brand-surface`).
5. **JavaScript minimal** : Garder le JavaScript Storefront sous 15 Ko (Alpine.js ou Vanilla JS minimal). Aucun import React dans le Storefront.
