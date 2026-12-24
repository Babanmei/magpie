import react from '@vitejs/plugin-react';
import { defineConfig } from 'vite';

// 开发时把接口转发给本机网关；生产环境由网关直接提供页面，同源访问。
export default defineConfig({
  plugins: [react()],
  build: { outDir: 'static', emptyOutDir: true },
  server: { host: '0.0.0.0', allowedHosts: true, proxy: { '/v1': 'http://127.0.0.1:8080', '/site': 'http://127.0.0.1:8080' } },
});
