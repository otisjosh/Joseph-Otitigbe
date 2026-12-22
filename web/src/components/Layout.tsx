import { useState } from 'react';
import { Link, NavLink, Outlet } from 'react-router-dom';
import { useAuth } from '../auth/useAuth';

const navItems = [
  { to: '/records', label: 'Records' },
  { to: '/keys', label: 'API keys' },
  { to: '/audit', label: 'Audit log' },
  { to: '/webhooks', label: 'Webhooks' },
];

export function Layout() {
  const { logout, roles } = useAuth();
  const [menuOpen, setMenuOpen] = useState(false);

  return (
    <div className="app-shell">
      <a className="skip-link" href="#main-content">Skip to content</a>
      <header className="app-header">
        <Link to="/records" className="brand" aria-label="Atlas Admin home" onClick={() => setMenuOpen(false)}>
          <span className="brand-mark" aria-hidden="true">A</span>
          <span>Atlas Admin</span>
        </Link>
        <button
          type="button"
          className="nav-toggle"
          aria-expanded={menuOpen}
          aria-controls="primary-navigation"
          onClick={() => setMenuOpen((open) => !open)}
        >
          Menu
        </button>
        <nav id="primary-navigation" className={`app-nav${menuOpen ? ' app-nav-open' : ''}`} aria-label="Primary">
          {navItems.map((item) => (
            <NavLink key={item.to} to={item.to} onClick={() => setMenuOpen(false)} className={({ isActive }) => `nav-link${isActive ? ' active' : ''}`}>
              {item.label}
            </NavLink>
          ))}
        </nav>
        <div className="header-actions">
          <span className="session-label" title={roles.map((role) => role.name).join(', ')}>
            Administrator
          </span>
          <button type="button" className="button button-secondary button-small" onClick={logout}>
            Log out
          </button>
        </div>
      </header>
      <main id="main-content" className="app-main">
        <Outlet />
      </main>
    </div>
  );
}
