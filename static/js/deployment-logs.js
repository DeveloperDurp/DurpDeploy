function olderLogsURL() {
	return `${location.pathname}?before=${this.olderBefore}`;
}

function isVisibleLogRow(row) {
	return row.isConnected && !row.closest('details:not([open])') &&
		row.getBoundingClientRect().height > 0;
}

// Both log views scroll the page and leave manually collapsed panels closed.
function logFollowing() {
	return {
		completedStatus: null,
		refreshStatus(status) {
			this.completedStatus = status;
			const badge = document.getElementById('status-badge');
			if (badge) window.htmx.trigger(badge, 'deployment-complete');
		},
		beforeStatusSwap(event) {
			if (!this.completedStatus || event.detail?.target?.id !== 'status-badge') return;
			const response = new DOMParser().parseFromString(event.detail.xhr.responseText, 'text/html');
			const status = response.querySelector('#status-badge')?.dataset.deploymentStatus;
			if (['pending', 'queued', 'pending_approval', 'running', 'publishing_artifact', 'awaiting_artifact_approval'].includes(status)) {
				event.detail.shouldSwap = false;
			}
		},
		followingLogs: false,
		logUpdate: null,
		logFrame: null,
		logScrollY: null,
		visibleLogRows() {
			return [...this.$root.querySelectorAll('[data-log-id]')]
				.filter(isVisibleLogRow);
		},
		logEndElement() {
			return this.visibleLogRows().reduce((latest, row) =>
				!latest || BigInt(row.dataset.logId) > BigInt(latest.dataset.logId) ? row : latest,
				null) || this.$refs.logEnd;
		},
		atLogEnd() {
			const last = this.logEndElement();
			if (!last) return false;
			const rect = last.getBoundingClientRect();
			return rect.bottom > 0 && rect.bottom <= innerHeight + 48;
		},
		trackLogScroll(event) {
			if (event?.type === 'scroll' && this.logScrollY !== null && Math.abs(scrollY - this.logScrollY) < 1) {
				this.logScrollY = null;
				return;
			}
			this.logScrollY = null;
			// A pending batch can move the tail before its follow frame.
			if (event?.type === 'scroll' && this.followingLogs && this.logUpdate &&
				scrollY >= this.logUpdate.scrollY - 1) return;
			this.followingLogs = !document.hidden && this.atLogEnd();
			if (this.logUpdate && !this.followingLogs) this.logUpdate.anchors = [];
		},
		logVisibilityChanged() {
			this.followingLogs = !document.hidden && this.atLogEnd();
		},
		pauseLogFollow(event) {
			if (event.type === 'touchstart' || event.deltaY < 0 ||
				['ArrowUp', 'PageUp', 'Home'].includes(event.key)) {
				this.followingLogs = false;
				if (this.logUpdate) this.logUpdate.anchors = [];
			}
		},
		resumeLogFollow() {
			this.followingLogs = true;
			this.scrollToLogs();
		},
		scrollToLogs() {
			if (document.hidden) return;
			const last = this.logEndElement();
			if (!last) return;
			const { bottom } = last.getBoundingClientRect();
			if (bottom > innerHeight || bottom <= 0) {
				last.scrollIntoView({ block: 'end', behavior: 'instant' });
				this.logScrollY = scrollY;
			}
		},
		beforeLogUpdate() {
			if (this.logUpdate) return;
			const rows = this.visibleLogRows();
			// Keep a surviving visible row fixed when retention removes earlier output.
			const anchors = rows.filter(row => {
				const rect = row.getBoundingClientRect();
				return rect.bottom > 0 && rect.top < innerHeight;
			}).map(row => ({ row, top: row.getBoundingClientRect().top }));
			this.logUpdate = { anchors, scrollY };
			this.$nextTick(() => {
				this.logFrame = requestAnimationFrame(() => {
					if (!this.logUpdate) return;
					if (!document.hidden) {
						if (this.followingLogs) this.scrollToLogs();
						else if (this.logUpdate.trimmed) {
							const anchor = this.logUpdate.anchors.find(item => isVisibleLogRow(item.row));
							if (anchor) {
								window.scrollBy({
									top: anchor.row.getBoundingClientRect().top - anchor.top, behavior: 'instant',
								});
								this.logScrollY = scrollY;
							}
						}
					}
					this.logUpdate = null;
				});
			});
		},
		stopLogFollowing() {
			cancelAnimationFrame(this.logFrame);
			this.logUpdate = null;
		},
	};
}

function ansibleLineStyle(line) {
	const heading = line.match(/^(PLAY \[.*\]|TASK \[.*\]|RUNNING HANDLER \[.*\]|PLAY RECAP)\s+\*+\s*$/);
	if (heading) return { line: heading[1], color: 'text-info', bold: true };
	if (/^(fatal|failed):|^ERROR!|^\[ERROR\]/.test(line)) return { line, color: 'text-error' };
	if (/^changed:|^\[WARNING\]/.test(line)) return { line, color: 'text-warning' };
	if (line.startsWith('ok:')) return { line, color: 'text-success' };
	if (line.startsWith('skipping:')) return { line, color: 'text-info' };
	return { line, color: '' };
}

function styleAnsibleRow(element, line) {
	const row = element.closest('[data-log-id]');
	row.classList.add('ansible-log-line');
	row.classList.toggle('ansible-log-blank', line.trim() === '');
	const timestamp = row.querySelector('[data-log-timestamp]');
	if (timestamp) {
		timestamp.title ||= timestamp.textContent.trim().slice(1, -1);
		timestamp.textContent = `[${timestamp.title.slice(-8)}]`;
	}
}

function renderAnsibleRecap(element, line) {
	if (line.includes('\x1b')) return false;
	const recap = line.match(/^(\S+\s+:\s+)(ok=\d+\s+changed=\d+\s+unreachable=\d+\s+failed=\d+(?:\s+(?:skipped|rescued|ignored)=\d+)*\s*)$/);
	if (!recap) return false;
	const colors = { ok: 'text-success', changed: 'text-warning',
		unreachable: 'text-error', failed: 'text-error', skipped: 'text-info',
		rescued: 'text-warning', ignored: 'text-warning' };
	const fragment = document.createDocumentFragment();
	fragment.append(document.createTextNode(recap[1]));
	let offset = 0;
	for (const count of recap[2].matchAll(/(ok|changed|unreachable|failed|skipped|rescued|ignored)=(\d+)/g)) {
		fragment.append(document.createTextNode(recap[2].slice(offset, count.index)));
		const span = document.createElement('span');
		span.className = Number(count[2]) === 0 ? 'ansible-recap-zero' : colors[count[1]];
		span.textContent = count[0];
		fragment.append(span);
		offset = count.index + count[0].length;
	}
	fragment.append(document.createTextNode(recap[2].slice(offset)));
	element.replaceChildren(fragment);
	return true;
}

function renderLogLine(element, line = element.textContent) {
	const ansible = element.closest('[data-log-kind]')?.dataset.logKind === 'ansible';
	const style = ansible ? ansibleLineStyle(line) : {};
	if (ansible) styleAnsibleRow(element, line);
	line = style.line ?? line;
	if (ansible && renderAnsibleRecap(element, line)) return;
	renderColoredLogLine(element, line, style);
}

function renderColoredLogLine(element, line, style) {
	const fragment = document.createDocumentFragment();
	let color = style.color ?? (/^\s*[-+]\/[-+]/.test(line) ? 'text-warning'
		: ({ '+': 'text-success', '-': 'text-error', '~': 'text-warning' })[line.trimStart().match(/^([+~-])\s/)?.[1]] || '');
	let bold = style.bold ?? false;
	const append = text => {
		if (!text) return;
		const span = document.createElement('span');
		span.className = [color, bold ? 'font-bold' : ''].filter(Boolean).join(' ');
		span.textContent = text;
		fragment.append(span);
	};
	let offset = 0;
	for (const match of line.matchAll(/\x1b\[([0-9;]*)m/g)) {
		append(line.slice(offset, match.index));
		for (const code of match[1].split(';').map(Number)) {
			if (code === 0) { color = ''; bold = false; }
			else if (code === 1) bold = true;
			else if (code === 22) bold = false;
			else if (code === 39) color = '';
			else if ([31, 91].includes(code)) color = 'text-error';
			else if ([32, 92].includes(code)) color = 'text-success';
			else if ([33, 93].includes(code)) color = 'text-warning';
		}
		offset = match.index + match[0].length;
	}
	append(line.slice(offset));
	element.replaceChildren(fragment);
}

function renderLogEntry(element, entry) {
	element.replaceChildren();
	const timestamp = document.createElement('span');
	timestamp.className = 'text-base-content/75 select-none';
	timestamp.dataset.logTimestamp = '';
	timestamp.textContent = `[${entry.display_timestamp}] `;
	element.append(timestamp);
	if (entry.step?.includes(' @ ')) {
		const step = document.createElement('span');
		step.className = 'text-accent';
		step.textContent = `[${entry.step}] `;
		element.append(step);
	}
	const message = document.createElement('span');
	element.append(message);
	renderLogLine(message, entry.line);
}

export function registerLogComponents(Alpine) {
	Alpine.data('ansibleLog', () => ({ init() { renderLogLine(this.$el); } }));
	Alpine.bind('logFollowing', () => ({
		'@htmx:before-swap.camel.window': 'beforeStatusSwap',
		'@scroll.window': 'trackLogScroll',
		'@resize.window': 'trackLogScroll',
		'@toggle.capture': 'trackLogScroll',
		'@visibilitychange.document': 'logVisibilityChanged',
		'@wheel.window.passive': 'pauseLogFollow',
		'@touchstart.window.passive': 'pauseLogFollow',
		'@keydown.window': 'pauseLogFollow',
	}));
	const encoder = new TextEncoder();
	const initialRows = element => [...element.querySelectorAll('[data-log-id]')]
		.map(node => ({ id: node.dataset.logId, node,
			bytes: encoder.encode(node.textContent).length }))
		.sort((a, b) => a.id.length - b.id.length || a.id.localeCompare(b.id));
	const trim = component => {
		while (component.retained.length > component.limit ||
			component.retainedBytes > component.byteLimit) {
			if (component.logUpdate) component.logUpdate.trimmed = true;
			const removed = component.retained.shift();
			component.retainedBytes -= removed.bytes;
			if (removed.node) removed.node.remove();
			else removed.panel.live.shift();
			component.olderBefore = component.retained[0]?.id ||
				(BigInt(removed.id) + 1n).toString();
		}
	};
	const initialize = component => {
		// We preserve retained rows explicitly, including in browsers without scroll anchoring.
		component.$el.style.overflowAnchor = 'none';
		component.retained = initialRows(component.$el);
		component.retainedBytes = component.retained.reduce((sum, row) => sum + row.bytes, 0);
		trim(component);
	};
	const retain = (component, row, entry) => {
		row.bytes = encoder.encode(JSON.stringify(entry)).length;
		component.retained.push(row);
		component.retainedBytes += row.bytes;
		trim(component);
	};
	Alpine.data('deploymentStream', ({ url, after, limit, byteLimit, olderBefore, stepKinds = [] }) => ({
		...logFollowing(),
		url,
		lastID: after,
		limit,
		byteLimit,
		olderBefore,
		olderLogsURL,
		retained: [],
		retainedBytes: 0,
		source: null,
		started: false,
		destroyed: false,
		init() {
			if (this.started) return;
			this.started = true;
			initialize(this);
			this.$nextTick(() => this.trackLogScroll());
			const address = new URL(this.url, location.href);
			address.searchParams.set('after', this.lastID);
			this.source = new EventSource(address);
			this.source.addEventListener('log', event => this.message(event));
			this.source.addEventListener('complete', event => {
				this.refreshStatus(JSON.parse(event.data).status);
				this.source?.close();
				this.source = null;
			});
		},
		message(event) {
			if (this.destroyed) return;
			const entry = JSON.parse(event.data);
			// SSE IDs are exact decimal strings, including beyond Number's range.
			entry.id = event.lastEventId;
			if (BigInt(entry.id) <= BigInt(this.lastID)) return;
			this.beforeLogUpdate();
			this.lastID = entry.id;
			const node = document.createElement('div');
			node.dataset.logId = entry.id;
			node.dataset.logKind = stepKinds[entry.step_index] || '';
			if (node.dataset.logKind === 'ansible') renderLogEntry(node, entry);
			else node.textContent = entry.line;
			this.$refs.logs.append(node);
			retain(this, { id: entry.id, node }, entry);
		},
		destroy() {
			this.stopLogFollowing();
			this.destroyed = true;
			if (this.source) this.source.close();
			this.source = null;
		},
	}));


	Alpine.data('deploymentStepLogs', ({ url, status, view }) => ({
		...logFollowing(),
		renderLogLine,
		renderEntry: renderLogEntry,
		url,
		deploymentID: view.deploymentID,
		lazySteps: Boolean(view.lazySteps),
		deploymentStatus: status,
		panels: (view.panels || []).map(panel => ({
			...panel,
			olderBefore: panel.olderBefore || '0',
			loaded: !view.lazySteps || panel.index < 0,
			loading: false,
			loadingOlder: false,
			loadError: false,
			errorMode: null,
			hasOlderHistory: false,
			loadedMaxID: '0',
			retainedBytes: 0,
			pending: [],
		})),
		lastID: view.lastID,
		limit: view.limit,
		byteLimit: view.byteLimit,
		olderBefore: view.olderBefore,
		olderLogsURL,
		retained: [],
		retainedBytes: 0,
		source: null,
		destroyed: false,
		panelToggled(position, isOpen) {
			if (!isOpen || !this.lazySteps) return;
			const panel = this.panels[position];
			if (!panel || panel.index < 0 || panel.loaded || panel.loading) return;
			void this.loadPanel(position);
		},
		retryPanel(position) {
			const panel = this.panels[position];
			if (!panel) return;
			if (panel.errorMode === 'older') void this.loadOlderPanel(position);
			else void this.loadPanel(position);
		},
		entryBytes(entry) {
			return encoder.encode(JSON.stringify(entry)).length;
		},
		drainPending(panel) {
			if (!panel.pending.length) return;
			let maxID = BigInt(panel.loadedMaxID || '0');
			const seen = new Set(panel.live.map(entry => entry.id));
			const additions = [];
			for (const entry of panel.pending) {
				if (seen.has(entry.id)) continue;
				if (BigInt(entry.id) > maxID) {
					additions.push(entry);
					seen.add(entry.id);
					maxID = BigInt(entry.id);
				}
			}
			panel.pending = [];
			if (additions.length) {
				panel.live = [...panel.live, ...additions];
				panel.retainedBytes += additions.reduce(
					(sum, entry) => sum + this.entryBytes(entry), 0,
				);
				panel.loadedMaxID = maxID.toString();
			}
		},
		trimPanel(panel) {
			if (panel.hasOlderHistory || panel.loadingOlder) return;
			while (panel.live.length > this.limit ||
				panel.retainedBytes > this.byteLimit) {
				if (this.logUpdate) this.logUpdate.trimmed = true;
				const removed = panel.live.shift();
				panel.retainedBytes -= this.entryBytes(removed);
				panel.olderBefore = panel.live[0]?.id ||
					(BigInt(removed.id) + 1n).toString();
			}
		},
		async loadPanel(position) {
			const panel = this.panels[position];
			if (!panel || panel.loading) return;
			panel.loading = true;
			panel.loadError = false;
			panel.errorMode = null;
			panel.pending = [];
			try {
				const response = await fetch(
					`/deployments/${this.deploymentID}/logs/page?step_index=${panel.index}`,
					{ headers: { Accept: 'application/json' } },
				);
				if (!response.ok) throw new Error(`HTTP ${response.status}`);
				const data = await response.json();
				if (this.destroyed) return;
				const items = Array.isArray(data.items) ? data.items : [];
				panel.live = items;
				panel.loadedMaxID = BigInt(data.last_id || '0').toString();
				panel.olderBefore = data.next_before || '0';
				panel.retainedBytes = items.reduce(
					(sum, entry) => sum + this.entryBytes(entry), 0,
				);
				this.drainPending(panel);
				this.trimPanel(panel);
				panel.loaded = true;
				this.$nextTick(() => this.trackLogScroll());
			} catch {
				if (!this.destroyed) {
					panel.loadError = true;
					panel.errorMode = 'initial';
					panel.pending = [];
				}
			} finally {
				if (!this.destroyed) panel.loading = false;
			}
		},
		async loadOlderPanel(position) {
			const panel = this.panels[position];
			if (!panel || panel.loadingOlder || !panel.olderBefore || panel.olderBefore === '0') return;
			panel.loadingOlder = true;
			panel.loadError = false;
			panel.errorMode = null;
			const panelEl = this.$root.querySelector(`details[data-step-index="${panel.index}"]`);
			const anchor = panelEl?.querySelector('[data-log-id]');
			const anchorTop = anchor?.getBoundingClientRect().top ?? 0;
			try {
				const response = await fetch(
					`/deployments/${this.deploymentID}/logs/page?step_index=${panel.index}&before=${encodeURIComponent(panel.olderBefore)}`,
					{ headers: { Accept: 'application/json' } },
				);
				if (!response.ok) throw new Error(`HTTP ${response.status}`);
				const data = await response.json();
				if (this.destroyed) return;
				const oldest = panel.live[0] ? BigInt(panel.live[0].id) : null;
				const older = (Array.isArray(data.items) ? data.items : [])
					.filter(entry => oldest === null || BigInt(entry.id) < oldest);
				if (older.length > 0) {
					panel.hasOlderHistory = true;
					panel.live = [...older, ...panel.live];
					panel.retainedBytes += older.reduce(
						(sum, entry) => sum + this.entryBytes(entry), 0,
					);
				}
				panel.olderBefore = data.next_before || '0';
				await this.$nextTick();
				if (anchor?.isConnected) {
					window.scrollBy({
						top: anchor.getBoundingClientRect().top - anchorTop,
						behavior: 'instant',
					});
				}
			} catch {
				if (!this.destroyed) {
					panel.loadError = true;
					panel.errorMode = 'older';
				}
			} finally {
				if (!this.destroyed) {
					panel.loadingOlder = false;
					this.drainPending(panel);
					this.trimPanel(panel);
				}
			}
		},
		showDeploymentMessages(event) {
			if (event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
			const panel = this.$root.querySelector('#deployment-messages');
			if (view.historical || !panel?.getClientRects().length) return;
			event.preventDefault();
			panel.open = true;
			panel.querySelector('summary')?.focus();
		},
		init() {
			initialize(this);
			if (this.lazySteps) {
				this.panels.forEach((panel, position) => {
					if (panel.index >= 0 && this.$root.querySelector(`details[data-step-index="${panel.index}"]`)?.open) {
						void this.loadPanel(position);
					}
				});
			}
			if (view.historical) return;
			this.$nextTick(() => this.trackLogScroll());
			// Cancellation can set terminal status before the runner writes final logs.
			const address = new URL(this.url, location.href);
			address.searchParams.set('after', this.lastID);
			this.source = new EventSource(address);
			this.source.addEventListener('log', event => this.message(event));
			this.source.addEventListener('complete', event => {
				this.finish(JSON.parse(event.data).status);
				if (document.getElementById('argocd-operation')) {
					document.body.dispatchEvent(new Event('argocd-deployment-complete'));
				}
				this.source?.close();
				this.source = null;
			});
		},
		terminal() {
			return ['succeeded', 'failed', 'cancelled', 'rejected', 'expired', 'cleanup_unconfirmed'].includes(this.deploymentStatus);
		},
		resolvePanel(entry) {
			let panel = this.panels.find(item => item.index === entry.step_index);
			if (!panel && entry.step && entry.step !== view.verificationLogName) {
				const matches = this.panels.filter(item => item.index >= 0 &&
					(entry.step === item.name || entry.step.startsWith(`${item.name} @ `)));
				if (matches.length === 1) panel = matches[0];
			}
			return panel ?? this.panels.find(item => item.index === -1);
		},
		applyPanelState(panel, entry) {
			if (entry.state) {
				const queuedCancel = entry.state === 'cancelled' &&
					entry.line === view.queuedCancellationLine;
				panel.state = queuedCancel ? 'not_run_queued' : entry.state;
				return;
			}
			if (panel.state !== 'pending') return;
			if (entry.line === 'Not run: skipped (outside_retry).') {
				panel.state = 'outside_retry';
			} else if (entry.line === 'Not run: skipped (operator_excluded).') {
				panel.state = 'skipped';
			} else {
				panel.state = 'unknown';
			}
		},
		appendLazyEntry(panel, entry) {
			if (panel.loading || panel.loadingOlder) {
				panel.pending.push(entry);
				return;
			}
			if (!panel.loaded) return;
			if (panel.loadedMaxID !== '0' && BigInt(entry.id) <= BigInt(panel.loadedMaxID)) return;
			panel.loadedMaxID = entry.id;
			this.beforeLogUpdate();
			panel.live.push(entry);
			panel.retainedBytes += this.entryBytes(entry);
			this.trimPanel(panel);
		},
		message(event) {
			const entry = JSON.parse(event.data);
			entry.id = event.lastEventId;
			if (BigInt(entry.id) <= BigInt(this.lastID)) return;
			this.lastID = entry.id;
			const panel = this.resolvePanel(entry);
			this.applyPanelState(panel, entry);
			if (this.lazySteps && panel.index >= 0) {
				this.appendLazyEntry(panel, entry);
				return;
			}
			this.beforeLogUpdate();
			panel.live.push(entry);
			retain(this, { id: entry.id, panel }, entry);
		},
		stateLabel(state) {
			return ({ waiting: 'Waiting for agents', running: 'Running',
				succeeded: 'Succeeded', failed: 'Failed', cancelled: 'Cancelled',
				skipped: 'Skipped (excluded)', outside_retry: 'Skipped (outside retry)',
				not_run: 'Not run', not_run_queued: 'Not run: cancelled while queued', unknown: 'State unavailable' })[state] ?? 'Pending';
		},
		emptyMessage(state) {
			if (state === 'not_run_queued') return 'No output exists because this step never started.';
			if (state === 'outside_retry') return 'Skipped because this deployment only retried a selected step.';
			if (state === 'skipped') return 'Skipped because this step was excluded from this deployment.';
			return 'No output yet.';
		},
		activeStepText() {
			if (this.terminal()) return `Deployment ${this.deploymentStatus.replaceAll('_', ' ')}`;
			if (['queued', 'publishing_artifact', 'awaiting_artifact_approval'].includes(this.deploymentStatus)) {
				return this.deploymentStatus.replaceAll('_', ' ');
			}
			const active = this.panels.find(panel => panel.index >= 0 && ['running', 'waiting'].includes(panel.state));
			if (active) return `${this.stateLabel(active.state)}: Step ${active.index + 1} — ${active.name}`;
			if (this.deploymentStatus === 'running') {
				const steps = this.panels.filter(panel => panel.index >= 0 && panel.state !== 'skipped');
				if (steps.length && steps.every(panel => panel.state === 'pending')) return 'Waiting for the first step update';
				if (steps.some(panel => panel.state === 'succeeded')) return 'Waiting for the next step update';
				return 'Deployment running — waiting for step status';
			}
			return 'Waiting to start';
		},
		statusChanged(event) {
			const target = event.target instanceof Element ? event.target : event.detail?.target;
			if (!(target instanceof Element) || target.id !== 'status-badge') return;
			this.deploymentStatus = target.dataset.deploymentStatus || target.textContent.trim();
			// The stream drains final logs before sending its complete event.
		},
		finish(status) {
			this.deploymentStatus = status;
			this.refreshStatus(status);
			for (const panel of this.panels) {
				if (panel.state === 'pending') panel.state = 'unknown';
				if (['running', 'waiting'].includes(panel.state)) {
					panel.state = 'unknown';
				}
			}
		},
		destroy() {
			this.destroyed = true;
			this.stopLogFollowing();
			this.source?.close();
			this.source = null;
		},
	}));
}
