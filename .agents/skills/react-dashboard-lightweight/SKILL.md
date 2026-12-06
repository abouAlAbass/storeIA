---
name: react-dashboard-lightweight
description: >-
  Règles strictes pour le Dashboard React léger et mobile-first. À activer
  pour tout travail dans web/dashboard/.
---

# React Dashboard Lightweight

## Quand l'activer
Tout travail dans `web/dashboard/`.

## Règles strictes

1. **Zéro duplication du Storefront** : Ne jamais recoder les composants du Storefront en React. L'aperçu en direct doit impérativement utiliser un `<iframe>` mobile (`390×844`) alimenté par `POST /api/preview/render`.
2. **Compression d'images côté client et upload direct R2** : Toutes les images uploadées par le vendeur doivent être compressées en WebP côté navigateur (`full` max `1080px`, `thumb` max `480px`) puis envoyées directement vers Cloudflare R2 via Presigned URL.
3. **Mobile-first** : Concevoir l'interface en mobile-first (les vendeurs algériens gèrent souvent leur boutique depuis leur smartphone).
4. **TypeScript strict et dépendances légères** : Utiliser TypeScript strict (`noImplicitAny: true`), zéro librairie lourde superflue (pas de Moment.js, pas de Lodash complet, pas d'éditeur Drag & Drop complexe en V1).
