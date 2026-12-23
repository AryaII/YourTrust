import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import App from './App';
import { makeDeps } from './deps';

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <App deps={makeDeps()} />
  </StrictMode>,
);
