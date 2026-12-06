import { Component, type ErrorInfo, type ReactNode } from "react";

interface Props {
  // what failed, for the message: "the panel", "the Health tab", …
  label: string;
  // a change of resetKey (the cluster) clears a caught error
  resetKey?: unknown;
  children: ReactNode;
}

interface State {
  error: Error | null;
}

// ErrorBoundary catches a render error below it and shows the error with
// a retry, so one broken view does not blank the whole panel. Retry
// renders the children again; a chunk that failed to download stays
// failed until the page reloads, so a reload is offered too.
export class ErrorBoundary extends Component<Props, State> {
  state: State = { error: null };

  static getDerivedStateFromError(error: unknown): State {
    return { error: error instanceof Error ? error : new Error(String(error)) };
  }

  componentDidCatch(error: unknown, info: ErrorInfo) {
    console.error(`${this.props.label} failed`, error, info.componentStack);
  }

  componentDidUpdate(prev: Props) {
    if (this.state.error && prev.resetKey !== this.props.resetKey) this.setState({ error: null });
  }

  render() {
    const { error } = this.state;
    if (!error) return this.props.children;
    return (
      <div className="empty error-boundary" role="alert">
        <p>
          {this.props.label} failed: {error.message}
        </p>
        <div className="error-boundary-actions">
          <button type="button" onClick={() => this.setState({ error: null })}>
            Retry
          </button>
          <button type="button" onClick={() => window.location.reload()}>
            Reload page
          </button>
        </div>
      </div>
    );
  }
}
