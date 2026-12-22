import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { BrowserRouter, Link, Navigate, Route, Routes } from 'react-router-dom';
import { ApiError } from './api/client';
import { AuthProvider } from './auth/AuthProvider';
import { RequireAuth } from './auth/RequireAuth';
import { Layout } from './components/Layout';
import { AuditPage } from './pages/audit/AuditPage';
import { KeysPage } from './pages/keys/KeysPage';
import { LoginPage } from './pages/LoginPage';
import { RecordsPage } from './pages/records/RecordsPage';
import { WebhookDetailPage } from './pages/webhooks/WebhookDetailPage';
import { WebhooksPage } from './pages/webhooks/WebhooksPage';

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 15_000,
      retry: (failureCount, error) => {
        if (error instanceof ApiError && error.status >= 400 && error.status < 500) {
          return false;
        }
        return failureCount < 2;
      },
    },
    mutations: {
      retry: false,
    },
  },
});

export function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <BrowserRouter basename="/admin">
        <AuthProvider>
          <Routes>
            <Route path="/login" element={<LoginPage />} />
            <Route element={<RequireAuth />}>
              <Route element={<Layout />}>
                <Route index element={<Navigate to="/records" replace />} />
                <Route path="/records" element={<RecordsPage />} />
                <Route path="/keys" element={<KeysPage />} />
                <Route path="/audit" element={<AuditPage />} />
                <Route path="/webhooks" element={<WebhooksPage />} />
                <Route path="/webhooks/:id" element={<WebhookDetailPage />} />
              </Route>
            </Route>
            <Route path="*" element={<NotFoundPage />} />
          </Routes>
        </AuthProvider>
      </BrowserRouter>
    </QueryClientProvider>
  );
}

function NotFoundPage() {
  return (
    <div className="full-page-state">
      <div className="state state-empty">
        <h1>Page not found</h1>
        <p>The dashboard route does not exist.</p>
        <Link className="button button-primary" to="/records">Go to records</Link>
      </div>
    </div>
  );
}
