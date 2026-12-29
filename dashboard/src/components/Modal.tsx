/**
 * The dialog every screen opens: the kit's `Modal`, with a place for what its
 * write controls were refused, and the one sentence for why it cannot be
 * closed while its write is out ([useWaiting]).
 *
 * A DIALOG'S HEAD AND FOOT ARE ROWS OF CONTROLS. A write control there drew
 * its refusal beside itself (`WriteButton`), in the foot's own wrapping row,
 * so the primary action and the refusal dropped onto left-aligned lines of
 * their own under the foot and left Cancel alone at its end. Here the foot,
 * the foot's start and the head's actions send their controls' refusals to a
 * place at the end of the body, above the foot, and the foot keeps its row
 * ([useRefusalPlace]).
 *
 * WHAT A PRESS CAME TO STAYS IN VIEW, whatever the body has been scrolled to: a
 * refusal at the end of a long body is a press that seems to have done nothing.
 * A dialog that says it by itself hands it over as `outcome`.
 *
 * EVERY DIALOG OPENS THROUGH HERE (`app/source.test.ts`): one opened on the
 * kit's `Modal` itself has no such place, and the first refusal of a control
 * in its foot would break the foot again.
 */

import type { ReactNode } from "react";
import { createPortal } from "react-dom";
import {
  ConfirmModal as KitConfirmModal,
  LayerHost,
  Modal as KitModal,
  useLayerContainer,
  type ConfirmModalProps as KitConfirmModalProps,
  type ModalProps as KitModalProps,
} from "@crewlethq/ui";
import { useWaiting } from "~/lib/waiting.ts";
import { RefusalsTo, useRefusalPlace } from "./WriteButton.tsx";

export interface ModalProps extends KitModalProps {
  /**
   * What the foot's button came to, such as a `SettingWriteStatus`: an element that is empty
   * while it has nothing to say. The place is drawn once one in it is not.
   */
  outcome?: ReactNode;
}

export interface ConfirmModalProps extends KitConfirmModalProps {
  /** What confirming came to, as a `Modal`'s. */
  outcome?: ReactNode;
}

/**
 * WHAT OPENS IN A DIALOG IS DRAWN OVER IT. The kit draws a list or a menu at the nearest layer,
 * which in a screen is the page's own (`AppShell`'s region), while a dialog of the whole window
 * stands on the body: a list opened in one was drawn under it, where no press reached it. So
 * such a dialog brings a layer of its own beside it. One drawn in the page's region, while Ask
 * Crewlet's column is open, shares that region's layer already.
 */
function OnItsLayer({ children }: { children: ReactNode }) {
  const onBody = useLayerContainer("viewport") === document.body;
  return onBody
    ? createPortal(<LayerHost takes="anchored">{children}</LayerHost>, document.body)
    : children;
}

export function Modal({
  children,
  footer,
  footerStart,
  headerActions,
  closeDisabledReason,
  outcome,
  ...rest
}: ModalProps) {
  const refusals = useRefusalPlace();
  const waiting = useWaiting();
  // A SLOT LEFT EMPTY STAYS EMPTY: the kit draws no band for a slot it was
  // not handed, and a wrapper around nothing would be handed one.
  const routed = (controls: ReactNode) =>
    controls === undefined || controls === null || controls === false || controls === "" ? (
      controls
    ) : (
      <RefusalsTo place={refusals.element}>{controls}</RefusalsTo>
    );
  if (!rest.open) return null;
  return (
    <OnItsLayer>
      <KitModal
        {...rest}
        // ONE SENTENCE FOR WHY IT CANNOT CLOSE, from where every dialog's
        // waiting words live; a dialog states its own only for a wait of its own.
        closeDisabledReason={closeDisabledReason ?? waiting.reason}
        footer={routed(footer)}
        footerStart={routed(footerStart)}
        headerActions={routed(headerActions)}
      >
        {children}
        <div className="modal-outcome">
          {outcome}
          {refusals.place}
        </div>
      </KitModal>
    </OnItsLayer>
  );
}

/** The kit's confirmation, saying why it cannot close and what it came to as a `Modal` does. */
export function ConfirmModal({ busyReason, children, outcome, ...rest }: ConfirmModalProps) {
  const waiting = useWaiting();
  if (!rest.open) return null;
  return (
    <OnItsLayer>
      <KitConfirmModal {...rest} busyReason={busyReason ?? waiting.reason}>
        {children}
        <div className="modal-outcome">{outcome}</div>
      </KitConfirmModal>
    </OnItsLayer>
  );
}
