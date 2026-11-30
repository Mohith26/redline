import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { BrowserRouter, Routes, Route, Navigate } from 'react-router-dom';

import { App } from './App';
import { StartPage } from './pages/StartPage';
import { InvestigationPage } from './pages/InvestigationPage';
import { FindingPage } from './pages/FindingPage';
import { BenchPage } from './pages/BenchPage';
import { ReplayModePage } from './pages/ReplayModePage';

import './styles/app.css';

const root = document.getElementById('root');
if (!root) throw new Error('missing #root');

createRoot(root).render(
  <StrictMode>
    <BrowserRouter>
      <Routes>
        <Route path="/" element={<App />}>
          <Route index element={<StartPage />} />
          <Route path="investigation/:id" element={<InvestigationPage />} />
          <Route path="finding/:id" element={<FindingPage />} />
          <Route path="bench" element={<BenchPage />} />
          {/* /replay with no id is the drag-drop landing page. /replay/:id
              tries the backend first and falls back to the drop zone. */}
          <Route path="replay" element={<ReplayModePage />} />
          <Route path="replay/:id" element={<ReplayModePage />} />
          <Route path="*" element={<Navigate to="/" replace />} />
        </Route>
      </Routes>
    </BrowserRouter>
  </StrictMode>,
);
