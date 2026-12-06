import imageCompression from 'browser-image-compression';
import type { UploadedImagePair } from '../types/dashboard';
import { api } from './api';

const MAX_R2_UPLOAD_BYTES = 400 * 1024; // 400 KiB strict backend limit

export interface CompressedWebPVariants {
  full: Blob;
  thumb: Blob;
  originalBytes: number;
}

/**
 * Compresses an uploaded image directly in the browser into two WebP variants:
 * - full: max 1080px, strictly <= 400 KiB
 * - thumb: max 480px, strictly <= 150 KiB
 */
export async function compressProductImageToWebP(file: File): Promise<CompressedWebPVariants> {
  const [fullFile, thumbFile] = await Promise.all([
    imageCompression(file, {
      maxWidthOrHeight: 1080,
      maxSizeMB: 0.36,
      useWebWorker: true,
      fileType: 'image/webp',
      initialQuality: 0.82,
    }),
    imageCompression(file, {
      maxWidthOrHeight: 480,
      maxSizeMB: 0.14,
      useWebWorker: true,
      fileType: 'image/webp',
      initialQuality: 0.78,
    }),
  ]);

  let fullBlob: Blob = fullFile;
  if (fullBlob.size > MAX_R2_UPLOAD_BYTES) {
    fullBlob = await imageCompression(fullFile, {
      maxWidthOrHeight: 1080,
      maxSizeMB: 0.3,
      useWebWorker: true,
      fileType: 'image/webp',
      initialQuality: 0.65,
    });
  }

  if (fullBlob.size > MAX_R2_UPLOAD_BYTES) {
    throw new Error('Image compressée toujours supérieure à 400 Ko. Choisissez une image plus légère.');
  }

  return {
    full: fullBlob,
    thumb: thumbFile,
    originalBytes: file.size,
  };
}

async function putBlobToPresignedR2(blob: Blob, variant: 'full' | 'thumb'): Promise<string> {
  const presigned = await api.presignUpload({
    content_type: 'image/webp',
    content_length: blob.size,
    variant,
  });

  const headers: Record<string, string> = {
    'Content-Type': presigned.required_headers['Content-Type'] ?? 'image/webp',
  };

  const uploadRes = await fetch(presigned.upload_url, {
    method: presigned.method || 'PUT',
    headers,
    body: blob,
  });

  if (!uploadRes.ok) {
    throw new Error(`Échec de l'upload R2 (${variant}): HTTP ${uploadRes.status}`);
  }

  return presigned.public_url || presigned.object_key;
}

/**
 * Compresses the image in the browser (full 1080px + thumb 480px WebP) and uploads
 * both variants directly to Cloudflare R2 using SigV4 presigned PUT URLs.
 */
export async function compressAndUploadProductImage(
  file: File,
  onStage?: (stage: 'compressing' | 'uploading') => void,
): Promise<UploadedImagePair> {
  onStage?.('compressing');
  const variants = await compressProductImageToWebP(file);
  const previewObjectUrl = URL.createObjectURL(variants.thumb);

  onStage?.('uploading');
  const [fullUrl, thumbUrl] = await Promise.all([
    putBlobToPresignedR2(variants.full, 'full'),
    putBlobToPresignedR2(variants.thumb, 'thumb'),
  ]);

  return {
    fullUrl,
    thumbUrl,
    fullBytes: variants.full.size,
    thumbBytes: variants.thumb.size,
    originalBytes: variants.originalBytes,
    previewObjectUrl,
  };
}
