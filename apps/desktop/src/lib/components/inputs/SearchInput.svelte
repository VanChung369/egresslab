<script lang="ts">
  import type { HTMLInputAttributes } from 'svelte/elements';
  import Icon from '$lib/components/icons/Icon.svelte';
  import TextInput from './TextInput.svelte';

  type Props = Omit<HTMLInputAttributes, 'value' | 'type'> & { value?: string };

  let { value = $bindable(''), ...rest }: Props = $props();
</script>

<search class="search">
  <span class="icon">
    <Icon name="search" />
  </span>
  <TextInput {...rest} type="search" leadingIcon bind:value />
</search>

<style>
  .search {
    position: relative;
    display: flex;
    min-width: 0;
  }

  .icon {
    position: absolute;
    left: 10px;
    top: 50%;
    transform: translateY(-50%);
    color: var(--color-text-muted);
    pointer-events: none;
  }
</style>
