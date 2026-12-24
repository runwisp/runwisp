<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { tick } from "svelte";
    import { Button, Input, Logo, Popover, extractErrorMessage } from "@runwisp/ui";
    import { KeyRound, Lock } from "@lucide/svelte";
    import { authApi, AuthRequiredError, RateLimitedError } from "#lib/api.ts";
    import { authStore } from "#lib/stores/index.ts";
    import { browserAuthEventBus } from "#lib/adapters/browser.ts";
    import { createLogger } from "@runwisp/common";
    import { ignis } from "#lib/ignis.js";

    const logger = createLogger("AuthModal");

    // Env var / command rendered as inline chips inside the hint callout.
    const chip =
        "rounded-[3px] border border-outline bg-surface-sunken px-1 py-0.5 font-mono text-[0.7rem] whitespace-nowrap text-on-surface";

    let isOpen = $state(false);
    let password = $state("");
    let error = $state("");
    let loading = $state(false);
    const authRequired = $derived(authStore.current.required);

    $effect(() => {
        // Auth status is loaded once by the root layout; this modal only reacts
        // to authStore.current (see the effect below). Loading here too would
        // double the /api/auth/status hit and re-trigger the layout's auth
        // effect, re-seeding /api/system + /api/daemon a second time.
        const disposeAuthRequired = browserAuthEventBus.onAuthRequired(() => {
            // Already showing: any further 401 must not wipe what the operator
            // is typing.
            if (!authRequired || isOpen) {
                return;
            }
            logger.info("Authentication required");
            isOpen = true;
            error = "";
            password = "";
        });

        return () => {
            disposeAuthRequired();
        };
    });

    $effect(() => {
        const status = authStore.current;

        if (!status.loaded) {
            return;
        }

        if (!status.required) {
            isOpen = false;
            error = "";
            password = "";
            return;
        }

        // Only show the login modal if unauthenticated (no valid cookie session
        // detected by the server).
        if (!status.authenticated) {
            isOpen = true;
        }
    });

    async function handleSubmit(e: SubmitEvent) {
        e.preventDefault();
        error = "";
        loading = true;

        try {
            // The login response sets the HttpOnly session cookie server-side;
            // the browser holds no copy of the session token. We just flip local auth state.
            const { readOnly } = await authApi.login(password);
            authStore.markAuthenticated(readOnly);
            isOpen = false;
            logger.info("Authentication successful");
            // Keep the password in the (now-removed) form until after it leaves
            // the DOM: password managers detect a successful login by the form
            // disappearing with its value intact, and offer to save it.
            await tick();
            password = "";
            // markAuthenticated() above flips authStore.current, which the root
            // layout's auth effect reacts to (connect streams, seed system, load
            // tasks/notifications). No separate success event needed.
        } catch (err) {
            if (err instanceof RateLimitedError && err.busy) {
                error = "RunWisp is busy checking other logins. Try again in a few seconds.";
            } else if (err instanceof RateLimitedError) {
                error = err.retryAfterSeconds
                    ? `Too many wrong passwords. Try again in ${String(err.retryAfterSeconds)} seconds.`
                    : "Too many attempts. Please wait a moment and try again.";
            } else if (err instanceof AuthRequiredError) {
                error = "Invalid password. Please try again.";
            } else {
                error = `Could not log in: ${extractErrorMessage(err)}`;
            }
            logger.error("Authentication failed", err);
        } finally {
            loading = false;
        }
    }
</script>

{#if isOpen}
    <!-- Purpose-built login gate (not the generic Modal): a non-closable, full
         viewport overlay that doubles as the mid-session re-auth screen. -->
    <div
        class="fixed inset-0 z-50 flex items-center justify-center p-4"
        role="dialog"
        aria-modal="true"
        aria-labelledby="auth-title"
    >
        <div class="absolute inset-0 scrim"></div>
        <!-- The brand smoke field (same as runwisp.com's hero) so the card
             doesn't float on a void. The overlay takes its pointer events. -->
        <canvas class="ignis" aria-hidden="true" {@attach ignis}></canvas>

        <div class="relative z-10 flex w-full max-w-sm flex-col rounded-[3px] p-8 glass">
            <div class="flex flex-col items-center gap-3 text-center">
                <!-- The canonical brand lockup (same as the app nav): the
                     flame beside the wordmark in the body sans at 700, brand
                     voice, deliberately out of the mono chrome. -->
                <div class="flex items-center gap-1">
                    <Logo size="lg" animated />
                    <span
                        id="auth-title"
                        class="font-sans text-2xl font-bold tracking-[-0.02em] text-on-surface"
                    >
                        RunWisp
                    </span>
                </div>
            </div>

            <form onsubmit={handleSubmit} class="mt-6 space-y-4">
                <!-- Password managers key saved credentials to a username field.
                     There isn't one, so give them a stable, hidden one (per
                     Chromium's documented pattern) rather than none: without it,
                     managers either skip the save prompt or save duplicate
                     entries each time the daemon's random per-boot password
                     rotates. -->
                <input
                    type="text"
                    name="username"
                    autocomplete="username"
                    value="runwisp"
                    readonly
                    hidden
                />
                <Input
                    type="password"
                    name="password"
                    autocomplete="current-password"
                    aria-label="Password"
                    placeholder="Enter password"
                    bind:value={password}
                    error={error || undefined}
                    readonly={loading}
                    autofocus
                >
                    {#snippet leadingIcon()}
                        <Lock size={16} />
                    {/snippet}
                </Input>
                <Button
                    type="submit"
                    variant="primary"
                    size="lg"
                    fullWidth
                    {loading}
                    disabled={loading || !password}
                >
                    Login
                </Button>
            </form>

            <div class="mt-4 flex justify-center">
                <Popover>
                    {#snippet trigger()}
                        <span
                            class="inline-flex cursor-pointer items-center gap-1.5 rounded-[3px] px-2 py-1 font-sans text-xs text-on-surface-muted hover:text-primary"
                        >
                            <KeyRound size={13} />
                            Where's my password?
                        </span>
                    {/snippet}
                    <div
                        class="flex max-w-[17rem] flex-col gap-2 text-xs leading-relaxed text-pretty text-on-surface-muted"
                    >
                        <p>
                            Running as a system service? Run
                            <code class={chip}>sudo runwisp password</code> on the host.
                        </p>
                        <p>
                            Set <code class={chip}>RUNWISP_PASSWORD</code>? That's the password.
                        </p>
                        <p>
                            Otherwise it changes each start. Print it with
                            <code class={chip}>runwisp password</code>.
                        </p>
                    </div>
                </Popover>
            </div>
        </div>
    </div>
{/if}

<style>
    .ignis {
        position: absolute;
        inset: 0;
        width: 100%;
        height: 100%;
        pointer-events: none;
        color: var(--rw-primary);
        --ignis-hot: var(--rw-primary-hover);
    }
</style>
