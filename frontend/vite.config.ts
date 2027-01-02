import { createHash } from 'node:crypto';
import { existsSync, readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { fileURLToPath, URL } from 'node:url';
import { defineConfig, type Plugin } from 'vite';
import react from '@vitejs/plugin-react';
import tailwindcss from '@tailwindcss/vite';

const ROOT_PWA_FILES = new Map<string, string>([
  ['/manifest.webmanifest', 'application/manifest+json; charset=utf-8'],
  ['/pwa-192x192.png', 'image/png'],
  ['/pwa-512x512.png', 'image/png'],
  ['/pwa-maskable-512x512.png', 'image/png'],
  ['/apple-touch-icon.png', 'image/png'],
]);

function pwaPlugin(outDir: string, publicDir: string): Plugin {
  return {
    name: 'ministrm-pwa',
    transformIndexHtml: {
      order: 'post',
      handler(html) {
        return html
          .replaceAll('href="/app-assets/manifest.webmanifest"', 'href="/manifest.webmanifest"')
          .replaceAll('href="/app-assets/pwa-192x192.png"', 'href="/pwa-192x192.png"');
      },
    },
    configureServer(server) {
      server.middlewares.use((req, res, next) => {
        const pathname = req.url?.split('?')[0];
        const contentType = pathname ? ROOT_PWA_FILES.get(pathname) : undefined;
        if (!pathname || !contentType) {
          next();
          return;
        }
        const filePath = resolve(publicDir, pathname.slice(1));
        if (!existsSync(filePath)) {
          next();
          return;
        }
        res.setHeader('Content-Type', contentType);
        res.end(readFileSync(filePath));
      });
    },
    closeBundle() {
      const swPath = resolve(outDir, 'sw.js');
      if (!existsSync(swPath)) return;
      const hash = createHash('sha256');
      const swTemplate = readFileSync(swPath, 'utf-8');
      hash.update(swTemplate);
      const indexPath = resolve(outDir, 'index.html');
      if (existsSync(indexPath)) {
        hash.update(readFileSync(indexPath));
      }
      const manifestPath = resolve(outDir, 'manifest.webmanifest');
      if (existsSync(manifestPath)) {
        hash.update(readFileSync(manifestPath));
      }
      const assetsDir = resolve(outDir, 'assets');
      if (existsSync(assetsDir)) {
        for (const name of readdirSync(assetsDir).sort()) {
          hash.update(name);
        }
      }
      const version = hash.digest('hex').slice(0, 12);
      const sw = swTemplate.replaceAll('__CACHE_VERSION__', version);
      writeFileSync(swPath, sw, 'utf-8');
    },
  };
}

const outDir = fileURLToPath(new URL('../static/react-app', import.meta.url));
const publicDir = fileURLToPath(new URL('./public', import.meta.url));

export default defineConfig({
  base: '/app-assets/',
  resolve: { alias: { '@': fileURLToPath(new URL('./src', import.meta.url)) } },
  plugins: [react(), tailwindcss(), pwaPlugin(outDir, publicDir)],
  build: {
    outDir: '../static/react-app',
    emptyOutDir: true,
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [
            { name: 'react-vendor', test: /node_modules[\\/](react|react-dom|react-router|scheduler)[\\/]/, priority: 30 },
            { name: 'echarts-vendor', test: /node_modules[\\/](echarts|zrender)[\\/]/, priority: 25 },
            { name: 'ui-vendor', test: /node_modules[\\/](radix-ui|@radix-ui|lucide-react|cmdk|sonner|@tanstack)[\\/]/, priority: 15 },
          ],
        },
      },
    },
  },
  server: {
    port: 5173,
    proxy: {
      '/api': {
        target: 'http://127.0.0.1:3005',
        changeOrigin: true,
      },
    },
  },
});
