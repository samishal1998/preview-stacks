<script setup lang="ts">
/**
 * The detail shell: breadcrumb, tabs, and the resolve-failure banner that gates the rest.
 *
 * A deployment whose spec will not resolve is not a dead end — the fix (its variables) lives on
 * the Config tab, so this sends the operator there rather than leaving them in front of an error
 * with no control in reach. Everything else stays unavailable until it resolves, because the
 * server cannot name the stack without the variables, and every action needs the stack name.
 */
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue';
import { api, query } from '../api/client';
import type { RuntimeResponse } from '../api/types';
import { authState, can } from '../composables/useAuth';
import { exploreUrl, showGrafana, stackQuery, stackServices } from '../composables/grafana';
import { settings } from '../composables/useSettings';
import { sentence } from '../composables/useFormat';
import { useRoute, useRouter } from 'vue-router';
import { dep, isShared, loadDetail, openDeployment, row } from '../composables/useDeployment';
import {
  act,
  actionError,
  busy,
  conflict,
  fromDanger,
  conflictJobId,
  pending,
  resetActions,
  whyDisabled,
} from '../composables/useDeploymentActions';
import ActionButton from '../components/ActionButton.vue';
import ConflictNote from '../components/ConflictNote.vue';
import ErrorNote from '../components/ErrorNote.vue';
import InfoHint from '../components/InfoHint.vue';
import RefreshButton from '../components/RefreshButton.vue';

const props = defineProps<{ id: string }>();
const router = useRouter();
const route = useRoute();

/* The tab strip scrolls sideways on a phone; a tab opened by URL must not sit off-screen. Again on
   resize: the page scrollbar can arrive after the first pass and narrow the strip under the tab.
   Horizontal only, so a resize never scrolls the page. */
const tabsEl = ref<HTMLElement>();
function showActiveTab(): void {
  const bar = tabsEl.value;
  const tab = bar?.querySelector('.router-link-active');
  if (!bar || !tab) return;
  const b = bar.getBoundingClientRect();
  const t = tab.getBoundingClientRect();
  if (t.right > b.right) bar.scrollLeft += t.right - b.right;
  else if (t.left < b.left) bar.scrollLeft -= b.left - t.left;
}
const tabsResize = new ResizeObserver(showActiveTab);
onMounted(() => tabsEl.value && tabsResize.observe(tabsEl.value));
onBeforeUnmount(() => tabsResize.disconnect());
watch(() => route.path, showActiveTab, { flush: 'post' });

/* The Danger tab prints errors from its own controls beside them (once it has a detail); the header would say them twice. */
const onDanger = computed(() => route.name === 'd.danger' && !!dep.detail && fromDanger.value);

const TABS = [
  { to: 'overview', label: 'Overview' },
  // Second, not buried: "the hostname does not work" is the most common question, and this is the
  // only tab that can answer it.
  { to: 'runtime', label: 'Containers & routes' },
  { to: 'config', label: 'Config & variables' },
  { to: 'axes', label: 'Axes' },
  { to: 'requires', label: 'Requires' },
  { to: 'logs', label: 'Logs' },
  // After Logs: a shell is what you reach for when the logs did not answer it.
  { to: 'terminal', label: 'Terminal' },
  { to: 'danger', label: 'Danger' },
] as const;

watch(
  () => props.id,
  (id) => {
    openDeployment(id);
    // A stale "refused" from the previous deployment must not greet the next one.
    resetActions();
  },
  { immediate: true },
);

// Nothing else re-reads the detail, so Busy and Asleep would outlive the job. The shell polls the
// list row; re-read when it flips. Two sources, so it fires on a change and not on every poll.
watch([() => row.value?.busy, () => !!row.value?.asleep], () => {
  if (dep.detail) void loadDetail();
});

/**
 * The whole stack in Grafana. Loki can only be asked by service name, and only /runtime knows them,
 * so it is read once per resolve. The compose declares them, so a stack that is down or asleep keeps
 * its link.
 */
const grafanaOn = computed(() => showGrafana(authState.grafana, can('developer'), !!settings.token));
const services = ref<string[]>([]);
watch(
  () => [dep.detail, grafanaOn.value] as const,
  async ([detail, on]) => {
    // Kept across a re-resolve of the same deployment, so the link does not blink.
    if (!detail?.stack || !on) {
      services.value = [];
      return;
    }
    const id = dep.id;
    const r = await api.get<RuntimeResponse>(`/api/deployments/${encodeURIComponent(id)}/runtime${query(dep.vars)}`);
    if (!r.ok || dep.id !== id) return;
    services.value = stackServices(r.body);
  },
  { immediate: true },
);
const grafanaHref = computed(() =>
  grafanaOn.value && dep.detail?.stack && services.value.length ? exploreUrl(authState.grafana!, stackQuery(dep.detail.stack, services.value)) : '',
);

// Land the operator on the editor when the spec will not resolve — but only from the tab that has
// nothing to show. Sending them away from Logs or Danger mid-read would be its own annoyance.
watch(
  () => dep.error,
  (err) => {
    if (err && router.currentRoute.value.name === 'd.overview') {
      void router.replace(`/deployments/${encodeURIComponent(props.id)}/config`);
    }
  },
);
</script>

<template>
  <div>
    <div class="page-head">
      <!-- The title takes the free space, not a spacer: a spacer that wrapped with the badges pushed
           them right on some widths and left them left on others. -->
      <div style="flex: 1 1 auto">
        <div class="mute" style="font-size: var(--t-sm)">
          <RouterLink to="/deployments">← Deployments</RouterLink>
        </div>
        <h1 style="font-size: var(--t-xl)">{{ id }}</h1>
        <div class="sub">
          <span v-if="dep.detail">
            stack <b>{{ dep.detail.stack }}</b>
          </span>
          <span v-else-if="dep.error">unresolved</span>
          <span v-else>loading…</span>
          · <RouterLink :to="{ path: '/jobs', query: { deployment: id } }">Jobs</RouterLink>
          <template v-if="grafanaHref">
            · <a :href="grafanaHref" target="_blank" rel="noopener">Grafana ↗</a>
          </template>
        </div>
      </div>
      <span v-if="dep.detail" class="badge" :class="dep.detail.kind">{{ sentence(dep.detail.kind) }}</span>
      <span v-if="dep.detail?.busy === true" class="badge busy"><span class="dot pulse" />Busy</span>
      <span
        v-else-if="dep.detail?.asleep"
        class="badge asleep"
        :title="`asleep since ${new Date(dep.detail.asleep.since).toLocaleString()} (${dep.detail.asleep.reason})`"
        ><span class="dot" />Asleep</span
      >
      <span v-if="dep.detail?.orchestrator === 'swarm'" class="badge" title="deployed as a swarm stack">{{ sentence(dep.detail.orchestrator) }}</span>
      <!--
        Deploy and Verify live HERE, on every tab — they are the product's routine actions, and they
        used to be reachable only through a tab named "Danger". Teardown stays there: the header
        carries what is safe to reach for, the Danger tab carries what deserves the walk.
      -->
      <!-- One flex unit, so the actions wrap as a group under the title; inside it Re-resolve may
           wrap, the Deploy/Verify pair never splits. -->
      <div v-if="dep.detail" class="row">
        <RefreshButton :run="loadDetail" label="Re-resolve" title="Read this deployment again and re-run its variable substitution" />
        <div class="row" style="flex-wrap: nowrap">
          <!-- Asleep: the primary action is to wake it — the same `up`, recorded as a wake. -->
          <ActionButton
            v-if="dep.detail.asleep"
            variant="primary"
            :pending="pending === 'wake'"
            :disabled="!!pending || busy"
            :title="whyDisabled('wake')"
            @click="act('wake')"
          >
            Wake
          </ActionButton>
          <ActionButton
            v-else
            variant="primary"
            :pending="pending === 'up'"
            :disabled="!!pending || busy"
            :title="whyDisabled('up')"
            @click="act('up')"
          >
            Deploy
          </ActionButton>
          <ActionButton
            :pending="pending === 'verify'"
            :disabled="!!pending || busy"
            :title="whyDisabled('verify')"
            @click="act('verify')"
          >
            Verify
          </ActionButton>
        </div>
      </div>
    </div>

    <ErrorNote v-if="actionError && !onDanger" :text="actionError" />
    <ConflictNote
      v-if="conflict && !onDanger"
      :conflict="conflict"
      :job-id="conflictJobId"
      style="margin-bottom: var(--s4)"
    />

    <nav ref="tabsEl" class="tabs" aria-label="Deployment sections">
      <RouterLink
        v-for="t in TABS"
        :key="t.to"
        :to="`/deployments/${encodeURIComponent(id)}/${t.to}`"
        >{{ t.label }}</RouterLink
      >
    </nav>

    <ErrorNote v-if="dep.error" :text="dep.error" title="Could not resolve this deployment.">
    </ErrorNote>
    <p v-if="dep.error" class="hint">
      If that message names a variable, add it under <b>Config &amp; variables</b> and press
      <b>Apply &amp; reload</b>.
      <InfoHint label="why the rest of the page is unavailable">
        Until the spec resolves there is no stack name, and every action on this deployment needs one.
      </InfoHint>
    </p>

    <p v-if="isShared" class="hint" style="margin-bottom: var(--s4)">
      Shared with every preview on this host.
      <InfoHint label="what a shared deployment is">
        A host singleton that previews borrow — a database, a queue, a registry mirror. It declares no
        axes, and tearing it down needs an explicit confirmation, because doing so destroys state
        every other deployment depends on.
      </InfoHint>
    </p>

    <RouterView v-slot="{ Component }">
      <Transition name="view" mode="out-in">
        <component :is="Component" />
      </Transition>
    </RouterView>
  </div>
</template>
