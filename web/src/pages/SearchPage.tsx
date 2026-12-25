import { Navigate, useLocation } from 'react-router-dom';

/**
 * Route `/search`: search lives on the home page now, as in the owner's prototype `Home.dc.html`. Old links
 * (`/search?q=…`, `/search?url=…`) are sent to `/` with the same query, replacing the history entry.
 */
export default function SearchPage() {
  const { search } = useLocation();
  return <Navigate to={{ pathname: '/', search }} replace />;
}
