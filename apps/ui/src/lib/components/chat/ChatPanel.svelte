<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { onDestroy, tick, untrack } from "svelte";
    import type { Run } from "@runwisp/common";
    import { followsEnd, Spinner } from "@runwisp/ui";
    import ChatComposer from "./ChatComposer.svelte";
    import { openChat } from "./chat-session.svelte";
    import ChatTurn from "./ChatTurn.svelte";

    // The whole chat the opened run is a turn of. Mounted once per chat.
    let {
        run,
        runs,
        readOnly,
        onShowLog,
        onTurn,
    }: {
        run: Run;
        /** The run list, which hears about turns started elsewhere. */
        runs: Run[];
        readOnly: boolean;
        onShowLog: () => void;
        /** A reply started this run: show it in the list. */
        onTurn: (run: Run) => void;
    } = $props();

    const session = openChat(
        untrack(() => run.chatId ?? run.id),
        (started) => {
            pinned = true;
            startedHere = started.id;
            onTurn(started);
        },
    );
    onDestroy(() => {
        session.leave();
    });

    const chatRuns = $derived(runs.filter((r) => r.chatId === run.chatId));
    const agentName = $derived(session.info?.agent === "codex" ? "Codex" : "Claude");

    let scroller = $state<HTMLElement | undefined>();
    let content = $state<HTMLElement | undefined>();
    let footerHeight = $state(0);
    // Follows the newest text until the reader scrolls up.
    let pinned = false;
    let lastTop = 0;
    // The turn a reply sent from here started: opening it keeps following.
    let startedHere: string | undefined;
    // Only another run moves the view, not each update of this one.
    const runId = $derived(run.id);

    function toEnd() {
        if (!scroller) return;
        scroller.scrollTo({ top: scroller.scrollHeight });
        lastTop = scroller.scrollTop;
    }

    // A finished turn opens at its start, where its answer can be read from the
    // top; one the agent still works on at its end.
    async function reveal(id: string) {
        await tick();
        pinned = id === session.last?.run.id && session.working;
        if (pinned) toEnd();
        else
            content
                ?.querySelector(`[data-run="${CSS.escape(id)}"]`)
                ?.scrollIntoView({ block: "start" });
    }

    $effect(() => {
        const id = runId;
        untrack(() => {
            const known = session.turns.some((turn) => turn.run.id === id);
            if (known && id === startedHere) {
                startedHere = undefined;
                return;
            }
            void (known ? Promise.resolve() : session.load(id)).then(() => reveal(id));
        });
    });

    $effect(() => {
        const known = chatRuns;
        untrack(() => {
            session.sync(known);
        });
    });

    $effect(() => {
        if (!content) return;
        const observer = new ResizeObserver(() => {
            if (pinned) toEnd();
        });
        observer.observe(content);
        return () => {
            observer.disconnect();
        };
    });

    function onscroll() {
        if (!scroller) return;
        pinned = followsEnd(scroller, lastTop, pinned, 40);
        lastTop = scroller.scrollTop;
    }
</script>

<div class="relative min-h-0 flex-1 bg-[var(--rw-con-bg)]" data-testid="chat">
    <div
        bind:this={scroller}
        {onscroll}
        class="absolute inset-0 overflow-y-auto"
        style:scroll-padding-top="calc(var(--rw-console-top) + 20px)"
    >
        <div
            bind:this={content}
            class="mx-auto flex max-w-[48rem] flex-col gap-7 px-5"
            style:padding-top="calc(var(--rw-console-top) + 20px)"
            style:padding-bottom="{footerHeight + 24}px"
        >
            {#each session.turns as turn (turn.run.id)}
                <ChatTurn
                    {turn}
                    agent={agentName}
                    onShowLog={turn.run.id === run.id ? onShowLog : undefined}
                    question={session.question}
                    signInCommand={turn === session.last ? session.info?.signInCommand : undefined}
                />
            {:else}
                {#if session.error}
                    <p class="text-sm text-danger-soft-text">{session.error}</p>
                {:else}
                    <Spinner size="sm" label="Loading chat" class="text-on-surface-faint" />
                {/if}
            {/each}
        </div>
    </div>
    {#if session.info}
        <div
            bind:clientHeight={footerHeight}
            class="pointer-events-none absolute inset-x-0 bottom-0 z-20 p-2 *:pointer-events-auto"
        >
            <ChatComposer {session} agent={agentName} {readOnly} />
        </div>
    {/if}
</div>
