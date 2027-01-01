import { Alert, Button } from 'antd';
import { errorText } from '../api/errors';
import { asUiError } from '../api/query';

/** A failed read: the server message (or the fallback by ErrorCode) and a retry button. */
export function QueryError({
  error,
  onRetry,
  retrying,
}: {
  error: unknown;
  onRetry?: () => void;
  /** The retry is running: the button spins instead of sending a second read. */
  retrying?: boolean;
}) {
  return (
    <Alert
      type="error"
      showIcon
      data-testid="query-error"
      message={errorText(asUiError(error))}
      action={
        onRetry ? (
          <Button size="small" loading={retrying} onClick={onRetry}>
            重试
          </Button>
        ) : undefined
      }
    />
  );
}

/** The part of a query result the two rules below read (a plain or an infinite query). */
export interface ReadState {
  isError: boolean;
  data?: unknown;
  error: unknown;
  isFetching: boolean;
  refetch: () => unknown;
}

/**
 * CI-C-020 (`docs/conventions.md` §4): the whole-page (or whole-section) error box {@link QueryError} is only for a
 * read that failed with nothing to show yet — TanStack Query's `isLoadingError`. A page that already shows data
 * keeps it when a later read fails (the refetch after a write, a retry, 加载更多) and shows this bar above its
 * content: the server's `message` and 重试. It renders nothing while the last read succeeded or when there is no
 * data. A 404 is the caller's own branch and still replaces the page. `onRetry` replaces the refetch, for a failed
 * 加载更多 that should ask for that page again.
 */
export function RefetchError({
  query,
  onRetry,
  error,
}: {
  query: ReadState;
  onRetry?: () => void;
  /** What to show instead of `query.error`, for a page that rewords some errors (the lookup page). */
  error?: unknown;
}) {
  if (!query.isError || query.data === undefined) return null;
  return (
    <div data-testid="refetch-error">
      <QueryError
        error={error ?? query.error}
        retrying={query.isFetching}
        onRetry={onRetry ?? (() => void query.refetch())}
      />
    </div>
  );
}
