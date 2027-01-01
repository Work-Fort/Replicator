import { federation } from '@module-federation/vite';
import solid from '@solidjs/vite-plugin';
import { defineConfig } from 'vite';

// `pnpm dev` sends the API's requests to a running daemon.
const replicator = process.env.REPLICATOR_URL ?? 'http://127.0.0.1:3266';

export default defineConfig({
  plugins: [
    solid(),
    federation({
      name: 'replicator',
      filename: 'remoteEntry.js',
      exposes: { './index': './src/index.tsx' },
      // Scope shares its copy of the components. Solid isn't shared: each
      // remote brings its own.
      shared: { '@voidable/ui': { singleton: true } },
      dts: false,
    }),
  ],
  server: { proxy: { '/v1': { target: replicator, changeOrigin: true } } },
  // The model viewer reads files in module workers.
  worker: { format: 'es' },
  // The files are served under /ui/, and by Scope's proxy under another path.
  base: './',
  build: { target: 'esnext', outDir: 'dist', emptyOutDir: true },
});
