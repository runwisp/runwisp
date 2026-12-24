// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

declare module "*.svelte" {
    import type { Component } from "svelte";
    const component: Component;
    export default component;
}

declare module "*.svg?raw" {
    const svg: string;
    export default svg;
}

declare module "*.webp" {
    const url: string;
    export default url;
}
