import type { ReactNode } from "react";
import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";

type Variant = "danger" | "primary";

interface ConfirmRequest {
  title: string;
  body: string;
  variant: Variant;
  // When set, the Approve button stays disabled until the user types this exact text.
  expect?: string;
  resolve: (ok: boolean) => void;
}

interface ConfirmContext {
  ask: (title: string, body: string, variant?: Variant, expect?: string) => Promise<boolean>;
}

const Ctx = createContext<ConfirmContext | null>(null);

export function ConfirmProvider({ children }: { children: ReactNode }) {
  const [req, setReq] = useState<ConfirmRequest | null>(null);
  const [typed, setTyped] = useState("");
  const dlgRef = useRef<HTMLDialogElement | null>(null);

  const ask = useCallback(
    (title: string, body: string, variant: Variant = "danger", expect?: string) =>
      new Promise<boolean>((resolve) => {
        setTyped("");
        setReq({ title, body, variant, expect, resolve });
      }),
    [],
  );

  useEffect(() => {
    if (req && dlgRef.current && !dlgRef.current.open) {
      dlgRef.current.showModal();
    }
  }, [req]);

  const approved = !req?.expect || typed === req.expect;

  const close = (ok: boolean) => {
    if (!req || (ok && !approved)) return;
    req.resolve(ok);
    dlgRef.current?.close();
    setReq(null);
  };

  const value = useMemo(() => ({ ask }), [ask]);

  return (
    <Ctx.Provider value={value}>
      {children}
      <dialog
        ref={dlgRef}
        onCancel={(e) => {
          e.preventDefault();
          close(false);
        }}
      >
        <h3 style={{ marginTop: 0 }}>{req?.title ?? "Confirm"}</h3>
        <p>{req?.body}</p>
        {req?.expect ? (
          <form
            className="confirm-expect"
            onSubmit={(e) => {
              e.preventDefault();
              close(true);
            }}
          >
            <label htmlFor="confirm-expect">
              Type <span className="mono">{req.expect}</span> to approve:
            </label>
            <input
              id="confirm-expect"
              className="mono"
              value={typed}
              onChange={(e) => setTyped(e.target.value)}
              autoComplete="off"
              spellCheck={false}
              autoFocus
            />
          </form>
        ) : null}
        <menu>
          <button onClick={() => close(false)}>Cancel</button>
          <button
            className={req?.variant ?? "danger"}
            onClick={() => close(true)}
            disabled={!approved}
          >
            Approve
          </button>
        </menu>
      </dialog>
    </Ctx.Provider>
  );
}

export function useConfirm() {
  const c = useContext(Ctx);
  if (!c) throw new Error("useConfirm must be used inside <ConfirmProvider>");
  return c;
}
