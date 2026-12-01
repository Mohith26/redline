import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { BrowserRouter, Routes, Route, Navigate } from 'react-router-dom';

import { App } from './App';
import { StartPage } from './pages/StartPage';
import { InvestigationPage } from './pages/InvestigationPage';
import { FindingPage } from './pages/FindingPage';
import { BenchPage } from './pages/BenchPage';
import { ReplayModePage } from './pages/ReplayModePage';
import { PerfPage } from './pages/PerfPage';

import { ROUTER_BASE } from './lib/env';
import './styles/app.css';

const root = document.getElementById('root');
if (!root) throw new Error('missing #root');

createRoot(root).render(
  <StrictMode>
    <BrowserRouter basename={ROUTER_BASE || undefined}>
      <Routes>
        <Route path="/" element={<App />}>
          <Route index element={<StartPage />} />
          <Route path="investigation/:id" element={<InvestigationPage />} />
          <Route path="finding/:id" element={<FindingPage />} />
          <Route path="demo/:id" element={<InvestigationPage demo key="demo-inv" />} />
          <Route path="demo/:id/finding" element={<FindingPage demo key="demo-finding" />} />
          <Route path="bench" element={<BenchPage />} />
          <Route path="replay" element={<ReplayModePage />} />
          <Route path="lab/perf" element={<PerfPage />} />
          <Route path="*" element={<Navigate to="/" replace />} />
        </Route>
      </Routes>
    </BrowserRouter>
  </StrictMode>,
);
