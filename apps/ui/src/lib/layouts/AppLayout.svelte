<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import {
        Activity,
        ArrowLeft,
        ChevronRight,
        RotateCcwClock,
        Eye,
        Gauge,
        Menu,
        PanelLeftClose,
        PanelLeftOpen,
        RadioTower,
        Search,
        ShieldOff,
        X,
    } from "@lucide/svelte";
    import { type Snippet, type Component, flushSync, tick } from "svelte";
    import { resolve } from "$app/paths";
    import { page } from "$app/state";
    import ConnectionStatusIndicator from "#lib/components/ConnectionStatusIndicator.svelte";
    import FeedbackCard from "#lib/components/FeedbackCard.svelte";
    import HeaderSearch from "#lib/components/HeaderSearch.svelte";
    import NotificationBell from "#lib/components/NotificationBell.svelte";
    import StaleConfigBanner from "#lib/components/StaleConfigBanner.svelte";
    import DemoBanner from "#lib/components/DemoBanner.svelte";
    import { authStore, headerSearchStore, systemStore, taskBarStore } from "#lib/stores/index.ts";
    import { StoredFlag, StoredSet } from "#lib/utils/stored-flag.svelte.ts";
    import { Badge, ThemeToggle, Logo, Heading, Link } from "@runwisp/ui";
    import type { Task } from "@runwisp/common";

    let {
        activePage,
        activeTaskName,
        activeTask,
        tasks = [],
        tasksLoading = false,
        children,
    }: {
        /** "overview", "runs", "resources", "notifications", or "" (task pages are identified by activeTaskName). */
        activePage: string;
        /** The task name in the open task page's URL, if any. */
        activeTaskName?: string | undefined;
        /** The task whose detail page is open, if any. */
        activeTask?: Task | undefined;
        tasks?: {
            name: string;
            group: string;
            icon: Component;
            /** Its latest run failed. */
            failing: boolean;
        }[];
        /** The task list hasn't loaded yet: show placeholders, not an empty list. */
        tasksLoading?: boolean;
        children: Snippet;
    } = $props();

    type TaskGroup = {
        name: string;
        /** The tasks shown: all of them, or only the open one while folded. */
        tasks: typeof tasks;
        count: number;
        open: boolean;
        failing: number;
    };

    let showGroupHeaders = $derived(new Set(tasks.map((t) => t.group)).size > 1);

    // Groups the operator folded, remembered per browser. Everything starts open.
    const collapsedGroups = new StoredSet("runwisp:sidebar-collapsed-groups");

    // One group per task group when there are several; otherwise a single
    // "Tasks" section, so a lone custom group name isn't shown as a header.
    // A folded group still shows the task whose page is open, so the sidebar
    // never loses track of where you are.
    let taskGroups: TaskGroup[] = $derived.by(() => {
        if (!showGroupHeaders) {
            return [{ name: "Tasks", tasks, count: tasks.length, open: true, failing: 0 }];
        }
        const groups: Record<string, typeof tasks> = {};
        for (const task of tasks) {
            (groups[task.group] ??= []).push(task);
        }
        return Object.entries(groups).map(([name, groupTasks]) => {
            const open = !collapsedGroups.has(name);
            return {
                name,
                tasks: open ? groupTasks : groupTasks.filter((t) => t.name === activeTaskName),
                count: groupTasks.length,
                open,
                failing: groupTasks.filter((t) => t.failing).length,
            };
        });
    });

    let sidebarOpen = $state(false);
    // Height of the header (+ stale-config banner) floating over the page
    // scroller; the scroller pads its top by it so content starts below and
    // scrolls up under the frosted header.
    let chromeHeight = $state(0);
    let connectionHeight = $state(0);
    let feedbackHeight = $state(0);
    // The header spans the scroller's scrollbar, so the page's 24px right inset
    // counts the bar: the content then ends under the header's own padding,
    // with classic (8px) and overlay (0px) scrollbars alike.
    let pageScroller = $state<HTMLElement | null>(null);
    let pageScrollbar = $state(0);
    // The header's lift is cast from under the page scroller, so once content
    // scrolls under the header it covers that drop. The header then takes the
    // frost bars' `shadow-float` halo, which reads on the white cards under it.
    let pageScrolled = $state(false);
    $effect(() => {
        const el = pageScroller;
        if (!el) return;
        const ro = new ResizeObserver(() => {
            pageScrollbar = el.offsetWidth - el.clientWidth;
        });
        ro.observe(el);
        return () => ro.disconnect();
    });
    // Between lg and 3xl the sidebar sits beside the page but can be folded
    // away for room; from 3xl it always shows. Below lg it is the drawer.
    const sidebarHidden = new StoredFlag("runwisp:sidebar-hidden");
    let searchOpen = $state(false);
    // While the task page's header is folded its row sits in the bar, and the
    // search field makes room for it by becoming a button, as on phones.
    const taskRow = $derived(taskBarStore.row);
    let headerSearch = $state<HeaderSearch | null>(null);
    let firstLink = $state<HTMLElement | null>(null);

    let lastPath = page.url.pathname;
    $effect(() => {
        const path = page.url.pathname;
        if (path !== lastPath) {
            lastPath = path;
            sidebarOpen = false;
            searchOpen = false;
        }
    });

    // Below md the header has no room for the search pill, so a search button
    // swaps the whole bar for the field, the way phone apps enter "search
    // mode". The back arrow leaves it and drops the query; blurring an empty
    // field leaves it too, while a live query keeps the bar open so the
    // operator can see the list is filtered.

    function openSearch() {
        // Render the field synchronously and focus it inside the tap handler:
        // iOS only raises the keyboard for a focus made during the gesture.
        flushSync(() => (searchOpen = true));
        headerSearch?.focus();
    }

    function closeSearch() {
        headerSearchStore.clear();
        searchOpen = false;
    }

    function onSearchFocusOut(e: FocusEvent) {
        const next = e.relatedTarget;
        if (
            next instanceof Node &&
            e.currentTarget instanceof Node &&
            e.currentTarget.contains(next)
        ) {
            return;
        }
        if (!headerSearchStore.query) searchOpen = false;
    }

    async function openDrawer() {
        sidebarOpen = true;
        await tick();
        firstLink?.focus();
    }

    function closeDrawer() {
        sidebarOpen = false;
    }

    function handleKey(e: KeyboardEvent) {
        if (e.key === "Escape" && sidebarOpen) {
            e.preventDefault();
            closeDrawer();
        }
    }

    // The drawer's open-focus target is the first sidebar link, whichever nav
    // link that happens to be (Overview, unless a sidebar without the static
    // nav is ever composed). An action rather than a special-cased snippet
    // call keeps every link rendered through the same markup.
    function registerFirstLink(node: HTMLElement, isFirst: boolean) {
        if (isFirst) firstLink = node;
    }
</script>

<svelte:window onkeydown={handleKey} />

{#snippet navLink(href: string, active: boolean, Icon: Component, label: string, first = false)}
    <!-- href is always resolve()d by the caller; the lint rule can't trace that through a parameter -->
    <!-- eslint-disable svelte/no-navigation-without-resolve -->
    <a
        {href}
        aria-current={active ? "page" : undefined}
        use:registerFirstLink={first}
        class="group flex items-center gap-3 rounded-[3px] px-3 py-2 font-mono text-sm font-medium {active
            ? 'text-primary-soft-text bevel-primary'
            : 'text-on-surface-muted hover:text-primary hover:bevel-neutral'}"
    >
        <!-- eslint-enable svelte/no-navigation-without-resolve -->
        <Icon
            size={18}
            class="shrink-0 {active
                ? 'text-primary'
                : 'text-on-surface-faint group-hover:text-on-surface-muted'}"
        />
        <span class="min-w-0 wrap-break-word">{label}</span>
    </a>
{/snippet}

<!-- `isolate`: every card's lift (theme.css `lift`) is cast into this root's
     bottom layer, under every card in the shell. It clips at the window edge,
     so nothing inside (a hidden tooltip) scrolls the document. -->
<div
    class="isolate flex h-screen w-full overflow-hidden bg-surface-sunken font-sans text-on-surface selection:bg-primary-soft selection:text-primary-soft-text"
>
    {#if sidebarOpen}
        <button
            type="button"
            aria-label="Close navigation"
            class="fixed inset-0 z-30 scrim lg:hidden"
            onclick={closeDrawer}
        ></button>
    {/if}

    <aside
        id="app-sidebar"
        aria-label="Primary"
        class="fixed inset-y-0 left-0 isolate z-40 flex w-64 flex-col bg-surface-raised transition-transform duration-150 ease-out lg:relative lg:isolation-auto lg:z-auto lg:translate-x-0 lg:bg-transparent {sidebarOpen
            ? 'translate-x-0'
            : '-translate-x-full'} {sidebarHidden.current ? 'lg:hidden 3xl:flex' : ''}"
    >
        <!-- Opaque card-coloured backings under the scroller, where the brand,
             feedback and connection cards sit: through the glass they show as a
             plain card, and nav that scrolls in passes over them and shows
             blurred. They also cast those cards' lift: the scroller would clip a
             shadow cast from inside it at the sidebar's edge. -->
        <div
            aria-hidden="true"
            class="absolute inset-x-2 top-2 -z-10 hidden h-[52px] rounded-[3px] bg-surface-raised lg:lift lg:z-auto lg:block"
        ></div>
        {#if feedbackHeight > 0}
            <div
                aria-hidden="true"
                class="absolute inset-x-2 -z-10 rounded-[3px] bg-surface-raised lg:lift lg:z-auto"
                style:bottom="{connectionHeight + 16}px"
                style:height="{feedbackHeight}px"
            ></div>
        {/if}
        <div
            aria-hidden="true"
            class="absolute inset-x-2 bottom-2 -z-10 rounded-[3px] bg-surface-raised lg:lift lg:z-auto"
            style:height="{connectionHeight}px"
        ></div>
        <!-- The brand and footer cards are sticky inside the scroller, so the
             nav scrolls under frost instead of stopping at a line. With no border
             beside it, a scrollbar track would stand alone as a grey stripe,
             so the thin scrollbar only shows while the pointer is over the nav. -->
        <div
            class="relative z-10 flex flex-1 [scrollbar-width:none] flex-col overflow-y-auto lg:[--rw-shadow-card:var(--rw-shadow-card-edge)]"
        >
            <!-- Brand, the same lockup as the website nav: the flame at 30px,
             wordmark in the body sans at 700. Brand voice, not chrome, so it
             deliberately stays out of the mono. It is sticky at the top of the
             nav scroller, a frost card level with the page header, so the nav
             scrolls under it. -->
            <div class="sticky top-0 z-10 lg:px-2 lg:pt-2">
                <div
                    class="flex h-[52px] items-center gap-2 border-b frost px-5 frost-sidebar lg:rounded-[3px] lg:border-0 lg:px-3 lg:shadow-card"
                >
                    <Logo size="md" animated />
                    <div class="flex flex-1 flex-col leading-none">
                        <span
                            class="font-sans text-[20px] font-bold tracking-[-0.02em] text-on-surface"
                        >
                            RunWisp
                        </span>
                    </div>
                    <button
                        type="button"
                        aria-label="Close navigation"
                        class="rounded-[3px] p-1 text-on-surface-muted hover:text-on-surface hover:bevel-neutral lg:hidden"
                        onclick={closeDrawer}
                    >
                        <X size={18} />
                    </button>
                </div>
            </div>

            <div class="px-2 pt-4 pb-6">
                <nav class="mb-6 space-y-0.5">
                    {@render navLink(
                        resolve("/"),
                        activePage === "overview",
                        Activity,
                        "Overview",
                        true,
                    )}
                    {@render navLink(
                        resolve("runs"),
                        activePage === "runs",
                        RotateCcwClock,
                        "All Runs",
                    )}
                    {@render navLink(
                        resolve("/resources"),
                        activePage === "resources",
                        Gauge,
                        "Resources",
                    )}
                </nav>

                {#if tasksLoading}
                    <div class="mt-4 space-y-0.5" role="status" aria-label="Loading tasks">
                        {#each [0, 1, 2, 3] as i (i)}
                            <div class="flex items-center gap-3 px-3 py-2">
                                <span class="size-[18px] animate-pulse rounded bg-outline-hover"
                                ></span>
                                <span
                                    class="h-3 animate-pulse rounded bg-outline-hover"
                                    style:width="{60 - i * 10}%"
                                ></span>
                            </div>
                        {/each}
                    </div>
                {:else}
                    {#each taskGroups as group, i (group.name)}
                        {#if showGroupHeaders}
                            <button
                                type="button"
                                aria-expanded={group.open}
                                aria-controls="sidebar-group-{i}"
                                class="mt-4 mb-2 flex w-full items-center gap-1.5 rounded-[3px] px-3 py-0.5 font-mono text-2xs font-medium tracking-[0.16em] text-on-surface-faint uppercase first:mt-0 hover:text-primary"
                                onclick={() => collapsedGroups.toggle(group.name)}
                            >
                                <ChevronRight
                                    size={12}
                                    class="-ml-1 shrink-0 {group.open ? 'rotate-90' : ''}"
                                    aria-hidden="true"
                                />
                                <span class="min-w-0 text-left wrap-break-word">{group.name}</span>
                                <!-- Folding a group never hides a failure. -->
                                {#if !group.open && group.failing > 0}
                                    <span
                                        class="rounded-[3px] bg-danger-soft px-1.5 py-0.5 tracking-normal text-danger-soft-text normal-case tabular-nums"
                                        title="{group.failing} failing"
                                    >
                                        {group.failing} failing
                                    </span>
                                {/if}
                                <span class="ml-auto tracking-normal tabular-nums">
                                    {group.count}
                                </span>
                            </button>
                        {:else}
                            <div
                                class="mb-2 px-3 font-mono text-2xs font-medium tracking-[0.16em] text-on-surface-faint uppercase"
                            >
                                {group.name}
                            </div>
                        {/if}
                        <nav
                            id="sidebar-group-{i}"
                            aria-label={showGroupHeaders ? group.name : undefined}
                            class="space-y-0.5 {showGroupHeaders ? 'mb-2' : 'mb-8'}"
                        >
                            {#each group.tasks as task (task.name)}
                                {@render navLink(
                                    resolve(`tasks/${task.name}`),
                                    task.name === activeTaskName,
                                    task.icon,
                                    task.name,
                                )}
                            {/each}
                        </nav>
                    {/each}
                {/if}
            </div>

            <div class="sticky bottom-0 mt-auto pb-2">
                <div bind:clientHeight={feedbackHeight}>
                    <FeedbackCard />
                </div>
                <div bind:clientHeight={connectionHeight}>
                    <ConnectionStatusIndicator />
                </div>
            </div>
        </div>
    </aside>

    <!-- The page is cards on the page tone, no hairlines between sidebar,
         header and content. From lg up the header is a card inset from the
         window edge; on a task page it joins the task strip below it into
         one card (header rounds only its top, the strip its bottom).
         Nothing here clips a card's lift. The page scroller runs to the window
         edge on the right and 2rem under the sidebar on the left (the sidebar
         is above it and its nav above that), so a card flush with the sidebar
         still casts to its left. The chrome takes the same insets as margins
         (--rw-shell-l/r) and the scroller as padding. -->
    <main
        class="group/main grid min-w-0 flex-1 grid-cols-1 grid-rows-[auto_minmax(0,1fr)] lg:[--rw-shell-r:0.5rem] {sidebarHidden.current
            ? 'lg:[--rw-shell-l:0.5rem] 3xl:-ml-8 3xl:[--rw-shell-l:2rem]'
            : 'lg:-ml-8 lg:[--rw-shell-l:2rem]'}"
    >
        <!-- The header is frosted glass over the page scroller, tinted with the
             card surface. On a task page it joins the task strip (the same
             frost) into one card. -->
        <!-- Under the page scroller, where the header sits: the same backing as
             the sidebar's, so the header glass reads as a plain card until the
             page scrolls under it. It casts the header's lift, under the page,
             except on a task page, where the strip casts it for both. -->
        <div
            aria-hidden="true"
            class="relative col-start-1 row-start-1 h-[52px] self-start bg-surface-raised lg:lift lg:mt-2 lg:mr-(--rw-shell-r) lg:ml-(--rw-shell-l) lg:rounded-[3px] lg:group-has-[[data-testid=task-strip]]/main:before:hidden"
        ></div>
        <div
            bind:clientHeight={chromeHeight}
            class="z-20 col-start-1 row-start-1 lg:mr-(--rw-shell-r) lg:ml-(--rw-shell-l) lg:pt-2"
        >
            <header
                class="@container relative flex h-[52px] items-center justify-between gap-2 border-b frost px-6 frost-raised group-has-[[data-testid=task-strip]]/main:border-transparent lg:rounded-[3px] lg:border-0 lg:group-has-[[data-testid=task-strip]]/main:rounded-b-none {pageScrolled
                    ? 'lg:shadow-float'
                    : 'lg:shadow-card-edge'}"
            >
                <div class="flex min-w-0 items-center gap-3 {taskRow ? 'flex-1' : ''}">
                    <button
                        type="button"
                        aria-label="Open navigation"
                        aria-expanded={sidebarOpen}
                        aria-controls="app-sidebar"
                        class="-ml-2 rounded-[3px] p-2 text-on-surface-muted hover:text-on-surface hover:bevel-neutral lg:hidden"
                        onclick={openDrawer}
                    >
                        <Menu size={20} />
                    </button>
                    <button
                        type="button"
                        aria-label={sidebarHidden.current ? "Show sidebar" : "Hide sidebar"}
                        title={sidebarHidden.current ? "Show sidebar" : "Hide sidebar"}
                        aria-expanded={!sidebarHidden.current}
                        aria-controls="app-sidebar"
                        class="-ml-2 hidden rounded-[3px] p-2 text-on-surface-muted hover:text-on-surface hover:bevel-neutral lg:block 3xl:hidden"
                        onclick={() => (sidebarHidden.current = !sidebarHidden.current)}
                    >
                        {#if sidebarHidden.current}
                            <PanelLeftOpen size={20} />
                        {:else}
                            <PanelLeftClose size={20} />
                        {/if}
                    </button>
                    {#if activeTask}
                        <!-- On a task page the breadcrumb is the page's primary heading:
                         the task name appears here and nowhere else. -->
                        <Heading
                            level={1}
                            size="md"
                            class="min-w-0 truncate {taskRow ? 'max-w-[200px] shrink-0' : ''}"
                        >
                            {activeTask.name}
                        </Heading>
                        {#if taskRow}
                            {@render taskRow()}
                        {/if}
                    {:else}
                        <span class="font-mono font-semibold text-on-surface capitalize">
                            {activeTaskName ?? activePage}
                        </span>
                    {/if}
                </div>

                <!-- Center: page search (filters the run list / searches log output).
                 Empty space when the active page registers no search. On phones
                 it is hidden until the search button opens it over the bar. -->
                <div
                    class="@container {searchOpen
                        ? 'absolute inset-0 z-10 flex items-center gap-2 bg-surface-raised px-4'
                        : 'hidden'} {taskRow
                        ? ''
                        : 'md:static md:z-auto md:flex md:min-w-48 md:flex-1 md:justify-center md:bg-transparent md:px-4 lg:px-8'}"
                    onfocusout={onSearchFocusOut}
                >
                    {#if searchOpen}
                        <button
                            type="button"
                            aria-label="Close search"
                            class="shrink-0 rounded-[3px] p-2 text-on-surface-muted hover:text-on-surface hover:bevel-neutral {taskRow
                                ? ''
                                : 'md:hidden'}"
                            onclick={closeSearch}
                        >
                            <ArrowLeft size={20} />
                        </button>
                    {/if}
                    <HeaderSearch bind:this={headerSearch} />
                </div>

                <div class="flex shrink-0 items-center gap-2 sm:gap-3">
                    {#if headerSearchStore.active}
                        <button
                            type="button"
                            aria-label="Search"
                            class="rounded-[3px] p-2 text-on-surface-muted hover:text-on-surface hover:bevel-neutral {taskRow
                                ? ''
                                : 'md:hidden'}"
                            onclick={openSearch}
                        >
                            <Search size={18} />
                        </button>
                    {/if}
                    {#if systemStore.stationEnabled}
                        <Link
                            href={systemStore.stationUrl}
                            external
                            variant="unstyled"
                            aria-label="Open this runner in RunWisp Station"
                            class="shrink-0 rounded-[3px] hover:bevel-stronger"
                        >
                            <Badge
                                variant="info"
                                tooltip="This runner is managed by RunWisp Station. Scheduling and dispatch happen in the station; this page shows what runs on this machine. Click to open it in the station."
                                tooltipPosition="bottom"
                            >
                                <RadioTower size={12} class="shrink-0" />
                                <span class="hidden sm:inline md:@max-5xl:hidden">
                                    RunWisp Station
                                </span>
                            </Badge>
                        </Link>
                    {/if}
                    <!-- Persistent on purpose: a daemon running with RUNWISP_AUTH=off
                     must never be mistaken for a secured instance. -->
                    {#if authStore.current.loaded && !authStore.current.required}
                        <Badge
                            variant="warning"
                            class="shrink-0"
                            tooltip="RUNWISP_AUTH=off is set: the API and Web UI are reachable without a password. Local/dev use only."
                            tooltipPosition="bottom"
                        >
                            <ShieldOff size={12} class="shrink-0" />
                            <span class="hidden sm:inline md:@max-5xl:hidden">Auth disabled</span>
                        </Badge>
                    {/if}
                    {#if authStore.current.readOnly}
                        <Badge
                            variant="default"
                            class="shrink-0"
                            tooltip="You signed in with the read-only password: you can view everything but not run, stop or change anything."
                            tooltipPosition="bottom"
                        >
                            <Eye size={12} class="shrink-0" />
                            <span class="hidden sm:inline md:@max-5xl:hidden">Read-only</span>
                        </Badge>
                    {/if}
                    <ThemeToggle />
                    <NotificationBell />
                </div>
            </header>

            <DemoBanner />
            <StaleConfigBanner />
        </div>

        <div
            bind:this={pageScroller}
            onscroll={(e) => (pageScrolled = e.currentTarget.scrollTop > 0)}
            class="relative col-start-1 row-span-2 row-start-1 overflow-y-auto scroll-smooth p-6 lg:pb-8"
            style:padding-top="{chromeHeight + 24}px"
            style:padding-left="calc(24px + var(--rw-shell-l, 0px))"
            style:padding-right="max(0px, 24px + var(--rw-shell-r, 0px) - {pageScrollbar}px)"
            style:scroll-padding-top="{chromeHeight}px"
        >
            {@render children()}
        </div>
    </main>
</div>
