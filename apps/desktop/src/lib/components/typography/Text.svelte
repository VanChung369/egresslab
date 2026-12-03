<script lang="ts">
  import type { Snippet } from 'svelte';
  import type { HTMLAttributes } from 'svelte/elements';
  import { defaultTextElement, type TextTone, type TextVariant } from './text';

  let {
    variant = 'default',
    as,
    tone = 'default',
    truncate = false,
    tabular = false,
    element = $bindable(),
    class: className = '',
    children,
    ...rest
  }: Omit<HTMLAttributes<HTMLElement>, 'class'> & {
    variant?: TextVariant;
    as?: string;
    tone?: TextTone;
    truncate?: boolean;
    tabular?: boolean;
    element?: HTMLElement;
    class?: string;
    children?: Snippet;
  } = $props();
</script>

<svelte:element
  this={as ?? defaultTextElement[variant]}
  bind:this={element}
  class={[
    `text-${variant}`,
    tone !== 'default' && `text-${tone}`,
    truncate && 'text-truncate',
    tabular && 'text-tabular',
    className
  ]}
  {...rest}
>
  {@render children?.()}
</svelte:element>
