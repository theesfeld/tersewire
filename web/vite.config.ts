import path from 'node:path';
import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';
import tailwindcss from '@tailwindcss/vite';

const BACKEND_ORIGIN = process.env.TERSEWIRE_API_ORIGIN || 'http://127.0.0.1:8080';

export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: {
    alias: {
      '@': path.resolve(__dirname, './src'),
    },
  },
  server: {
    host: '127.0.0.1',
    port: 5173,
    proxy: {
      '/api': {
        target: BACKEND_ORIGIN,
        changeOrigin: true,
      },
      '/graphql': {
        target: BACKEND_ORIGIN,
        changeOrigin: true,
      },
      '/media': {
        target: BACKEND_ORIGIN,
        changeOrigin: true,
      },
    },
  },
  experimental: {
    renderBuiltUrl(filename, { hostType }) {
      if (hostType === 'js') {
        return {
          runtime: `((document.querySelector('meta[name="tersewire-base-path"]')?.getAttribute('content') || '').replace(/\\/+$/, '') + '/' + ${JSON.stringify(filename)})`,
        };
      }
      return { relative: false };
    },
  },
  build: {
    target: 'es2022',
    sourcemap: false,
    cssMinify: true,
    rollupOptions: {
      output: {
        manualChunks(id) {
          if (
            /[\\/]node_modules[\\/](react|react-dom|scheduler|react-router|react-router-dom|zustand)[\\/]/.test(
              id,
            )
          ) {
            return 'vendor';
          }
        },
      },
    },
  },
});
