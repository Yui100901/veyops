import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

export default defineConfig(() => {
  const host = process.env.HOST || '127.0.0.1';
  const target =
    host === '0.0.0.0'
      ? '127.0.0.1'
      : host === '::'
        ? '[::1]'
        : host.includes(':')
          ? '[' + host + ']'
          : host;
  const port = Number(process.env.PORT || 3000);
  const web = Number(process.env.WEB_DEV_PORT || 5173);
  if (![port, web].every((n) => Number.isInteger(n) && n > 0 && n <= 65535) || port === web)
    throw new Error('PORT and WEB_DEV_PORT must be valid, distinct TCP ports.');
  return {
    plugins: [react()],
    server: {
      host: '127.0.0.1',
      port: web,
      strictPort: true,
      proxy: { '/api': { target: 'http://' + target + ':' + port, ws: true } },
    },
  };
});
