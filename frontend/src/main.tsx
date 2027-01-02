import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { RouterProvider } from 'react-router/dom';
import { QueryClientProvider } from '@tanstack/react-query';
import { MotionProvider } from '@/lib/motion';
import { tryReloadForChunkError } from '@/lib/chunk-reload';
import { registerServiceWorker } from '@/lib/pwa';
import './index.css';
import { router } from './router';
import { queryClient } from './query';
import { syncTheme } from './preferences';

window.addEventListener('vite:preloadError', (event) => {
  if (tryReloadForChunkError()) {
    event.preventDefault();
  }
});

syncTheme();
registerServiceWorker();

createRoot(document.getElementById('app')!).render(
  <StrictMode>
    <QueryClientProvider client={queryClient}>
      <MotionProvider>
        <RouterProvider router={router} />
      </MotionProvider>
    </QueryClientProvider>
  </StrictMode>,
);
