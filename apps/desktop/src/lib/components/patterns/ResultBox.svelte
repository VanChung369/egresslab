<script lang="ts">
  import type { Snippet } from 'svelte';
  import Icon from '$lib/components/icons/Icon.svelte';

  let {
    tone,
    title,
    description,
    monoText,
    trailing
  }: {
    tone: 'success' | 'critical';
    title: string;
    description?: string;
    monoText?: string;
    trailing?: Snippet;
  } = $props();
</script>

<div class="result {tone}">
  <span class="shield">
    <Icon name={tone === 'success' ? 'shield-check' : 'shield-x'} size={20} />
  </span>
  <div class="copy">
    <strong class="title">{title}</strong>
    {#if description}
      <span class="text-secondary">{description}</span>
    {/if}
    {#if monoText}
      <span class="text-code mono-line">{monoText}</span>
    {/if}
  </div>
  {#if trailing}
    <div class="trailing">{@render trailing()}</div>
  {/if}
</div>

<style>
  .result {
    display: flex;
    gap: 14px;
    align-items: flex-start;
    padding: 16px;
    border-radius: var(--radius-card);
    border: 1px solid var(--color-border-strong);
    color: var(--color-text);
  }

  .result.success {
    border-color: var(--color-success-border);
    background: var(--color-success-background);
  }

  .result.critical {
    border-color: var(--color-critical-border);
    background: var(--color-critical-background);
  }

  .shield {
    flex: none;
    display: grid;
    place-items: center;
    width: 40px;
    height: 40px;
    border-radius: 50%;
    border: 1.5px solid currentColor;
  }

  .success .shield {
    color: var(--color-success);
  }

  .critical .shield {
    color: var(--color-critical);
  }

  .copy {
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    gap: 4px;
    min-width: 0;
  }

  .title {
    font-size: 15px;
    font-weight: 600;
  }

  .mono-line {
    font-size: 14px;
    color: var(--color-text);
  }

  .trailing {
    flex: none;
  }
</style>
