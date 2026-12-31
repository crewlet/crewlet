/**
 * How long each `findBy…` and `waitFor` waits, for the suites in jsdom (through
 * `setup.ts`) and for the layout suites, which load nothing else of it, alike.
 *
 * Testing Library's default is a second: a wall-clock budget on rendering work
 * that a loaded machine outruns, and that the cases which had outgrown it each
 * carried an override of their own for. `bounds.ts` says what this figure is
 * anchored to.
 */

import { configure } from "@testing-library/react";
import { WAIT_BOUND_MS } from "./bounds.ts";

configure({ asyncUtilTimeout: WAIT_BOUND_MS });
