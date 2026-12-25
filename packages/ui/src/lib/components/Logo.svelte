<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import logoSvg from "../assets/runwisp-logo.svg?raw";
    import flame from "../assets/runwisp-flame.webp";

    interface Props {
        size?: "xs" | "sm" | "md" | "lg" | "xl";
        /** The burning brand flame, always brand teal. The flat mark stays under reduced motion. */
        animated?: boolean;
        class?: string;
    }

    let { size = "md", animated = false, class: className = "" }: Props = $props();

    const sizeClasses = {
        xs: "w-4 h-4",
        sm: "w-5 h-5",
        // md is the nav lockup size: 30px.
        md: "w-7.5 h-7.5",
        lg: "w-8 h-8",
        xl: "w-12 h-12",
    };
</script>

<!-- The mark is flat currentColor (matching the website's brand mark), so the
     brand teal comes from text-primary and any caller can override it. -->
<span class="inline-flex text-primary {sizeClasses[size]} {className}" aria-hidden="true">
    {#if animated}
        <img src={flame} alt="" class="h-full w-full motion-reduce:hidden" />
    {/if}
    <!-- SVG body is a static, repo-vendored asset imported via Vite's ?raw loader. -->
    <span class="h-full w-full {animated ? 'hidden text-wisp-500 motion-reduce:block' : 'block'}">
        <!-- eslint-disable-next-line svelte/no-at-html-tags -->
        {@html logoSvg}
    </span>
</span>

<style>
    span :global(svg) {
        width: 100%;
        height: 100%;
    }
</style>
