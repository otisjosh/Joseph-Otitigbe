import { useState, type FormEvent } from 'react';
import { Navigate, useLocation, useNavigate } from 'react-router-dom';
import { ApiError } from '../api/client';
import { useAuth } from '../auth/useAuth';

export function LoginPage() {
  const { status, login } = useAuth();
  const navigate = useNavigate();
  const location = useLocation();
  const [apiKey, setApiKey] = useState('');
  const [remember, setRemember] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  if (status === 'authenticated') {
    return <Navigate to="/records" replace />;
  }

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    setError(null);
    setBusy(true);
    try {
      await login(apiKey, remember);
      setApiKey('');
      const from = (location.state as { from?: string } | null)?.from;
      navigate(from && from !== '/login' ? from : '/records', { replace: true });
    } catch (caught) {
      if (caught instanceof ApiError && (caught.status === 401 || caught.status === 403)) {
        setError('That API key is invalid or does not have administrator permission.');
      } else {
        setError(caught instanceof Error ? caught.message : 'Unable to sign in.');
      }
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="login-page">
      <div className="login-card">
        <div className="login-brand">
          <span className="brand-mark" aria-hidden="true">A</span>
          <div>
            <h1>Atlas Admin</h1>
            <p className="muted">Administrator dashboard</p>
          </div>
        </div>
        <p>
          Sign in with an administrator API key. The key is sent only to this Atlas origin and is
          never written to localStorage or committed to the repository.
        </p>
        <form onSubmit={submit} className="stack">
          <label className="field">
            <span>Administrator API key</span>
            <input
              type="password"
              value={apiKey}
              onChange={(event) => setApiKey(event.target.value)}
              autoComplete="off"
              spellCheck={false}
              autoFocus
              required
              placeholder="atlas_…"
            />
          </label>
          <label className="checkbox-field">
            <input
              type="checkbox"
              checked={remember}
              onChange={(event) => setRemember(event.target.checked)}
            />
            <span>Remember for this tab only</span>
          </label>
          <p className="hint">
            Without this option the key stays in memory and is cleared when the page reloads.
            Session storage is still readable by scripts running on this origin, so use a dedicated,
            expiring administrator key.
          </p>
          {error ? <p className="field-error" role="alert">{error}</p> : null}
          <button type="submit" className="button button-primary button-block" disabled={busy}>
            {busy ? 'Checking key…' : 'Sign in'}
          </button>
        </form>
      </div>
    </div>
  );
}
