export function CursorPagination({
  hasNext,
  hasPrevious,
  onNext,
  onPrevious,
  busy = false,
}: {
  hasNext: boolean;
  hasPrevious: boolean;
  onNext: () => void;
  onPrevious: () => void;
  busy?: boolean;
}) {
  return (
    <nav className="pagination" aria-label="Pagination">
      <button
        type="button"
        className="button button-secondary"
        onClick={onPrevious}
        disabled={!hasPrevious || busy}
      >
        Previous
      </button>
      <button
        type="button"
        className="button button-secondary"
        onClick={onNext}
        disabled={!hasNext || busy}
      >
        Next
      </button>
    </nav>
  );
}
