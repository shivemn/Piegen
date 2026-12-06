<script lang="ts">
	// A decision's verdict in words, in its colour.
	let { verdict }: { verdict: 'allow' | 'require_approval' | 'deny' | string } = $props();
	const label: Record<string, string> = { allow: 'Allowed', require_approval: 'Asked you', deny: 'Denied' };
	const tone: Record<string, string> = { allow: 'text-allow', require_approval: 'text-ask', deny: 'text-deny' };
</script>

<span class="font-semibold {tone[verdict] ?? 'text-slate'}">{label[verdict] ?? verdict}</span>
