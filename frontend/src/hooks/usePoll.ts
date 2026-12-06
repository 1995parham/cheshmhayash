import { useEffect } from "react";

// usePoll runs load at once and then every ms milliseconds while the page
// is visible. A hidden page (another browser tab, a minimised window)
// stops the timer; when the page shows again, load runs at once and the
// timer starts again.
//
// Each run of the effect has its own AbortSignal, which is aborted when
// load, ms or key changes or the view unmounts. Pass it to the api call
// and check signal.aborted before you set state, so a reply that was
// started for an old cluster or old filters cannot overwrite a newer one.
// key is an extra re-run trigger (the manual refresh counter).
export function usePoll(load: (signal: AbortSignal) => void, ms: number, key?: unknown): void {
  // biome-ignore lint/correctness/useExhaustiveDependencies: key is the intentional re-run trigger.
  useEffect(() => {
    const ctl = new AbortController();
    let timer: number | undefined;
    const run = () => load(ctl.signal);
    const start = () => {
      if (timer === undefined) timer = window.setInterval(run, ms);
    };
    const stop = () => {
      window.clearInterval(timer);
      timer = undefined;
    };
    const onVisibility = () => {
      if (document.hidden) {
        stop();
      } else {
        run();
        start();
      }
    };

    run();
    if (!document.hidden) start();
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      ctl.abort();
      stop();
      document.removeEventListener("visibilitychange", onVisibility);
    };
  }, [load, ms, key]);
}
