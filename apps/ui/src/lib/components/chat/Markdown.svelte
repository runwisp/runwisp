<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { lexer, type MarkedToken, type Token } from "marked";
    import { CodeBlock, Prose } from "@runwisp/ui";
    import { safeHref } from "./chat-blocks";

    // Agent output is untrusted: it is drawn from parsed tokens, never as HTML,
    // and an image is only a link, since loading one can carry data out.
    let { text }: { text: string } = $props();

    let tokens = $derived(lexer(text));

    // marked types a token any extension could have added too; we load none.
    const isKnown = (token: Token): token is MarkedToken => !("extensionOnly" in token);
</script>

<Prose size="sm" class="wrap-anywhere [&_li]:text-on-surface [&_p]:text-on-surface">
    <!-- Absurdly deep nesting overflows the parser: show such an answer as it is. -->
    <svelte:boundary>
        {@render all(tokens)}
        {#snippet failed()}
            <p class="whitespace-pre-wrap">{text}</p>
        {/snippet}
    </svelte:boundary>
</Prose>

{#snippet all(list: Token[] | undefined)}
    {#each list?.filter(isKnown) as token, i (i)}
        {@render one(token)}
    {/each}
{/snippet}

{#snippet one(token: MarkedToken)}
    {#if token.type === "paragraph"}
        <p>{@render all(token.tokens)}</p>
    {:else if token.type === "heading"}
        <!-- An answer is a part of the page: its titles stay below the page's own. -->
        <h4>{@render all(token.tokens)}</h4>
    {:else if token.type === "code"}
        <div class="not-prose my-3">
            <CodeBlock code={token.text} size="sm" />
        </div>
    {:else if token.type === "list"}
        <svelte:element
            this={token.ordered ? "ol" : "ul"}
            start={token.start === "" ? undefined : token.start}
        >
            {#each token.items as item, i (i)}
                <li>{@render all(item.tokens)}</li>
            {/each}
        </svelte:element>
    {:else if token.type === "checkbox"}
        {token.checked ? "☑ " : "☐ "}
    {:else if token.type === "blockquote"}
        <blockquote>{@render all(token.tokens)}</blockquote>
    {:else if token.type === "table"}
        <div class="overflow-x-auto">
            <table>
                <thead>
                    <tr>
                        {#each token.header as cell, i (i)}
                            <th style:text-align={cell.align}>{@render all(cell.tokens)}</th>
                        {/each}
                    </tr>
                </thead>
                <tbody>
                    {#each token.rows as row, r (r)}
                        <tr>
                            {#each row as cell, i (i)}
                                <td style:text-align={cell.align}>{@render all(cell.tokens)}</td>
                            {/each}
                        </tr>
                    {/each}
                </tbody>
            </table>
        </div>
    {:else if token.type === "hr"}
        <hr />
    {:else if token.type === "strong"}
        <strong>{@render all(token.tokens)}</strong>
    {:else if token.type === "em"}
        <em>{@render all(token.tokens)}</em>
    {:else if token.type === "del"}
        <del>{@render all(token.tokens)}</del>
    {:else if token.type === "codespan"}
        <code class="before:hidden after:hidden">{token.text}</code>
    {:else if token.type === "br"}
        <br />
    {:else if token.type === "link" || token.type === "image"}
        {const href = $derived(safeHref(token.href))}
        {#if href}
            <!-- eslint-disable-next-line svelte/no-navigation-without-resolve -->
            <a {href} target="_blank" rel="noopener noreferrer">
                {#if token.type === "link"}
                    {@render all(token.tokens)}
                {:else}
                    {token.text || token.href}
                {/if}
            </a>
        {:else}
            {token.text}
        {/if}
    {:else if token.type === "text" && token.tokens}
        {@render all(token.tokens)}
    {:else if token.type === "text" || token.type === "escape" || token.type === "html"}
        {token.text}
    {/if}
{/snippet}
