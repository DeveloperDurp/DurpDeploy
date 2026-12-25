import Alpine from 'alpinejs'
import htmx from 'htmx.org'
import { createVariablesPage } from './variables.js'
import { createStepVariables } from './step-variables.js'
import { handleBoostedError, handleBoostedSendError, initNavigationFavicon, isBoostedRequest } from './navigation.js'
import { registerLogComponents } from './deployment-logs.js'
import { holdArgoSetupSubmit, importArgoSetup } from './argocd-setup.js'
import './argocd-admin.js'

window.Alpine = Alpine
window.htmx = htmx
initNavigationFavicon();
document.addEventListener('change', importArgoSetup);
document.addEventListener('submit', holdArgoSetupSubmit, true);

// The keyboard can shrink the visible viewport without resizing the page.
if (window.visualViewport) {
	const viewport = window.visualViewport;
	const updateDialogViewport = () => {
		document.documentElement.style.setProperty('--dialog-viewport-height', `${viewport.height}px`);
		document.documentElement.style.setProperty('--dialog-viewport-top', `${viewport.offsetTop}px`);
	};
	viewport.addEventListener('resize', updateDialogViewport);
	viewport.addEventListener('scroll', updateDialogViewport);
	updateDialogViewport();
}

function focusFormField(field) {
	// Touch users choose when to open the on-screen keyboard.
	if (!matchMedia('(pointer: coarse)').matches) field?.focus();
}

document.addEventListener('htmx:beforeTransition', (event) => {
	if (event.target.id === 'home-deployments' &&
		matchMedia('(prefers-reduced-motion: reduce)').matches) {
		event.preventDefault();
	}
});

document.addEventListener('htmx:beforeCleanupElement', (event) => {
	Alpine.destroyTree(event.detail.elt);
});

document.addEventListener('htmx:beforeSwap', (event) => {
	if (event.detail.xhr.status >= 400 &&
		event.detail.xhr.getResponseHeader('HX-Retarget')) {
		event.detail.shouldSwap = true;
	}
	const target = event.detail.target;
	if (['home-deployments', 'rollout-status-panel', 'status-badge'].includes(target.id) &&
		document.getElementById('rerun-confirmation')?.open) {
		event.detail.shouldSwap = false;
	}
	// A status poll must not replace unchanged controls or interrupt an action.
	if (target.id === 'rollout-status-panel' && event.detail.shouldSwap) {
		const host = target.parentElement;
		if (target.querySelector('form [data-disabled-by-htmx]') || host?.lastRolloutStatus === event.detail.serverResponse) {
			event.detail.shouldSwap = false;
		} else if (host) {
			host.lastRolloutStatus = event.detail.serverResponse;
		}
	}
	if (target.hasAttribute('data-artifact-gates') &&
		target.contains(document.activeElement)) {
		event.detail.shouldSwap = false;
	}
});

document.addEventListener('htmx:afterRequest', (event) => {
	const element = event.detail.elt;
	if (element.dataset.terraformReview !== undefined &&
		!event.detail.successful) {
		element.querySelector('.terraform-plan').textContent =
			'Resource changes could not be loaded. Reload this page to retry.';
	}
});

let chartLibrary;

function durpdeployAuthInterceptor(request) {
	const authorization = request.headers?.Authorization;
	if (typeof authorization === 'string' && authorization.length > 0 &&
		!/^Bearer\s/i.test(authorization) && !/^Basic\s/i.test(authorization)) {
		request.headers.Authorization = 'Bearer ' + authorization;
	}
	return request;
}

function swaggerOperationSearch() {
	return { fn: {
		opsFilter(tags, filter) {
			const query = filter.trim().toLowerCase();
			return tags.map((group, tag) => tag.toLowerCase().includes(query) ? group
				: group.update('operations', operations => operations.filter(operation =>
					`${operation.get('method')} ${operation.get('path')}`.toLowerCase().includes(query),
				))).filter(group => group.get('operations').size > 0);
		},
	} };
}

Alpine.data('apiDocs', () => {
	let ui;
	let observer;
	let alive = true;
	return {
		target: location.origin + '/api/v1',
		error: '',
		query: '',
		matchCount: null,
		get noMatches() { return this.matchCount === 0; },
		get matchLabel() {
			if (this.noMatches) return 'No operations match this search.';
			return this.matchCount === 1 ? '1 matching operation' : `${this.matchCount} matching operations`;
		},
		filterOperations(event) {
			this.query = event.target.value;
			this.applyOperationFilter();
		},
		applyOperationFilter() {
			if (!alive || !ui) return;
			ui.layoutActions.updateFilter(this.query);
			this.matchCount = this.query.trim() ? ui.specSelectors.taggedOperations().reduce(
				(count, group) => count + group.get('operations').size, 0,
			) : null;
		},
		async init() {
			try {
				if (!window.SwaggerUIBundle) {
					await new Promise((resolve, reject) => {
						const script = document.createElement('script');
						script.src = '/static/swagger-ui/swagger-ui-bundle.js';
						script.onload = resolve;
						script.onerror = () => { script.remove(); reject(new Error('Swagger bundle could not be loaded')); };
						document.head.appendChild(script);
					});
				}
				if (!alive || !this.$el.isConnected) return;
				const mount = this.$el.querySelector('#swagger-ui');
				// Swagger's icon buttons do not supply accessible names.
				observer = new MutationObserver(() => {
					for (const button of mount.querySelectorAll('.copy-to-clipboard button:not([aria-label])')) {
						button.setAttribute('aria-label', button.closest('.curl-command') ? 'Copy cURL command' : 'Copy response');
					}
				});
				observer.observe(mount, { childList: true, subtree: true });
				ui = window.SwaggerUIBundle({
					url: '/api/swagger/spec', dom_id: '#swagger-ui', deepLinking: true,
					presets: [window.SwaggerUIBundle.presets.apis],
					plugins: [window.SwaggerUIBundle.plugins.DownloadUrl, swaggerOperationSearch],
					requestInterceptor: durpdeployAuthInterceptor, layout: 'BaseLayout',
					onComplete: () => this.applyOperationFilter(),
				});
				window.ui = ui;
			} catch {
				if (alive && this.$el.isConnected) this.error = 'API documentation could not be loaded.';
			}
		},
		destroy() {
			alive = false;
			observer?.disconnect();
			if (window.ui === ui) delete window.ui;
		},
	};
});

function loadChartLibrary(src) {
	if (!chartLibrary) {
		chartLibrary = new Promise((resolve, reject) => {
			const script = document.createElement('script');
			script.src = src;
			script.onload = () => resolve(window.DashboardChart);
			script.onerror = () => {
				script.remove();
				chartLibrary = null;
				reject(new Error('Chart bundle could not be loaded'));
			};
			document.head.appendChild(script);
		});
	}
	return chartLibrary;
}

Alpine.data('homeCharts', () => {
	// Keep Chart instances outside Alpine's reactive proxy.
	let charts = [], observer, request, Chart, refreshTimer;
	let destroyed = false;
	return {
		days: [], totals: [], loading: true, error: false, ready: false, empty: false,
		init() {
			refreshTimer = setInterval(() => this.load(), 30000);
			return this.load();
		},
		label(status) {
			return ({ succeeded: 'Succeeded', failed: 'Failed', cancelled: 'Cancelled',
				running: 'Running', pending: 'Pending', pending_approval: 'Awaiting approval',
				queued: 'Queued', publishing_artifact: 'Publishing artifact',
				awaiting_artifact_approval: 'Awaiting artifact approval',
				rejected: 'Rejected', expired: 'Expired',
				cleanup_unconfirmed: 'Cleanup unconfirmed' })[status] || status;
		},
		daySummary(day) {
			return Object.entries(day.counts).map(([status, count]) =>
				`${this.label(status)}: ${count}`).join(', ') || 'No deployments';
		},
		async load() {
			if (destroyed) return;
			request?.abort();
			request = new AbortController();
			this.loading = this.days.length === 0;
			this.error = false;
			try {
				const response = await fetch('/dashboard/activity', {
					signal: request.signal, headers: { Accept: 'application/json' },
				});
				if (!response.ok) throw new Error('Activity could not be loaded');
				const days = await response.json();
				if (destroyed) return;
				if ((this.ready || this.empty) && JSON.stringify(days) === JSON.stringify(this.days)) return;
				this.days = days;
				const counts = {};
				for (const [status, count] of days.flatMap(day => Object.entries(day.counts))) {
					counts[status] = (counts[status] || 0) + count;
				}
				this.totals = Object.entries(counts).map(([status, count]) =>
					({ status, count, label: this.label(status) }));
				this.empty = this.totals.length === 0;
				if (this.empty) { this.ready = false; return; }
				Chart = await loadChartLibrary(this.$el.dataset.chartSrc);
				if (destroyed) return;
				this.ready = true;
				await this.$nextTick();
				if (destroyed) return;
				this.render();
				observer ??= new MutationObserver(() => this.render());
				observer.observe(document.documentElement, {
					attributes: true, attributeFilter: ['data-theme'],
				});
			} catch (error) {
				if (!destroyed && error.name !== 'AbortError') this.error = true;
			} finally {
				if (!destroyed) this.loading = false;
			}
		},
		render() {
			if (destroyed || !this.$el.isConnected) return;
			const ink = getComputedStyle(this.$el).color;
			const colors = this.totals.map(item => {
				const token = this.$el.querySelector(`[data-chart-color="${item.status}"]`);
				return token ? getComputedStyle(token).color : ink;
			});
			const options = {
				responsive: true, maintainAspectRatio: false, animation: false,
				color: ink, plugins: { legend: { position: 'bottom',
					labels: { color: ink, boxWidth: 12, boxHeight: 12 } } },
			};
			const configs = [{
				type: 'doughnut', options,
				data: {
					labels: this.totals.map(item => item.label),
					datasets: [{ data: this.totals.map(item => item.count),
						backgroundColor: colors, borderWidth: 0 }],
				},
			}, {
				type: 'bar',
				options: { ...options, scales: {
					x: { stacked: true, grid: { display: false },
						ticks: { color: ink, maxRotation: 0, maxTicksLimit: 7 } },
					y: { stacked: true, beginAtZero: true,
						ticks: { color: ink, precision: 0 }, grid: { color:
							getComputedStyle(this.$refs.gridColor).color } },
				} },
				data: {
					labels: this.days.map(day => day.date.slice(5)),
					datasets: this.totals.map((item, index) => ({
						label: item.label, backgroundColor: colors[index],
						data: this.days.map(day => day.counts[item.status] || 0),
					})),
				},
			}];
			configs.forEach((config, index) => {
				if (charts[index]) {
					charts[index].data = config.data;
					charts[index].options = config.options;
					charts[index].update('none');
				} else {
					const canvas = index === 0 ? this.$refs.outcomes : this.$refs.activity;
					charts[index] = new Chart(canvas, config);
				}
			});
		},
		destroy() {
			destroyed = true;
			clearInterval(refreshTimer);
			request?.abort();
			observer?.disconnect();
			charts.forEach(chart => chart.destroy());
		},
	};
});

// Re-fetch history entries rather than storing protected page content.
htmx.config.historyCacheSize = 0;
htmx.config.historyRestoreAsHxRequest = false;

htmx.onLoad((root) => {
	if (!document.querySelector('meta[name="csrf-token"]')) return;
	const links = [...root.querySelectorAll('a[href]')];
	if (root.matches?.('a[href]')) links.push(root);
	for (const link of links) {
		if (!link.getAttribute('href').startsWith('/') || link.origin !== location.origin ||
			link.hash || link.target || link.hasAttribute('download') ||
			link.closest('[hx-boost], [data-hx-boost], [x-data="backNavigation"]') ||
			link.matches('[hx-get], [hx-post], [hx-put], [hx-patch], [hx-delete]') ||
			/^\/(login|logout|auth|api|static|swagger|healthz|\.well-known)(\/|$)/.test(link.pathname) ||
			link.pathname === '/settings/security/reauth/oidc' ||
			/^\/deployments\/\d+\/artifact-gates\/\d+\/artifact$/.test(link.pathname) ||
			link.pathname.endsWith('/logs.txt')) continue;
		link.setAttribute('hx-boost', 'true');
		link.setAttribute('hx-target', '#page-content');
		link.setAttribute('hx-select', '#page-content');
		link.setAttribute('hx-select-oob', '#app-navbar');
		link.setAttribute('hx-swap', 'outerHTML show:window:top');
		link.setAttribute('hx-sync', 'body:replace');
		link.setAttribute('hx-indicator', '#navigation-loading');
		htmx.process(link);
	}
});

const pendingNavRequests = new Set();
let restoreSubnavFocus = false;

function trackNavRequest(xhr) {
	if (!xhr) return;
	pendingNavRequests.add(xhr);
	xhr.addEventListener('loadend', () => pendingNavRequests.delete(xhr), { once: true });
	const list = document.querySelector('[data-deployment-list]');
	if (list) htmx.trigger(list, 'htmx:abort');
}

document.addEventListener('htmx:beforeRequest', (event) => {
	if (!isBoostedRequest(event.detail.requestConfig)) {
		if (pendingNavRequests.size > 0 &&
			event.target.closest?.('[data-deployment-list]')) {
			event.preventDefault();
		}
		return;
	}
	if (!event.defaultPrevented) {
		trackNavRequest(event.detail.xhr);
		const elt = event.detail.elt;
		restoreSubnavFocus = Boolean(
			elt?.closest?.('[data-project-subnav]') &&
			document.activeElement?.closest?.('[data-project-subnav]')
		);
	}
	const menus = [...document.querySelectorAll('#app-navbar details[open], [data-project-subnav] details[open]')];
	const focusedMenu = menus.find((menu) => menu.contains(document.activeElement));
	for (const menu of menus) menu.open = false;
	focusedMenu?.querySelector(':scope > summary')?.focus({ preventScroll: true });
});

function setFilterError(message) {
	const el = document.getElementById('deployment-filter-error');
	if (!el) return;
	el.textContent = message;
	el.hidden = !message;
}

document.addEventListener('htmx:afterSwap', (event) => {
	if (event.target.id === 'deployments-content') { setFilterError(''); return; }
	if (event.target.id !== 'page-content' || !isBoostedRequest(event.detail.requestConfig)) return;
	const keepTab = restoreSubnavFocus;
	restoreSubnavFocus = false;
	const hasHeaderSave = document.querySelector('#project-settings-panel, form[action$="/notifications"]');
	if (keepTab && !hasHeaderSave) {
		const activeTab = document.querySelector('[data-project-subnav] [aria-current="page"]');
		if (activeTab) { activeTab.focus({ preventScroll: true }); return; }
	}
	document.getElementById('page-content')?.focus({ preventScroll: true });
});
document.addEventListener('htmx:afterRequest', (event) => {
	if (event.detail?.successful) return;
	if (isBoostedRequest(event.detail?.requestConfig)) restoreSubnavFocus = false;
	else if (event.target?.closest?.('#deployment-filters') && event.detail?.xhr?.status >= 400) {
		setFilterError('Could not refresh deployments. Showing previous results.');
	}
});
document.addEventListener('htmx:beforeSwap', handleBoostedError);
document.addEventListener('htmx:sendError', (event) => {
	if (isBoostedRequest(event.detail?.requestConfig)) {
		restoreSubnavFocus = false;
		if (!event.defaultPrevented) handleBoostedSendError(event);
		return;
	}
	if (event.target?.closest?.('#deployment-filters')) {
		const msg = 'Could not refresh deployments. Showing previous results.';
		setFilterError(msg);
		window.showToast(msg, 'error', event.detail.elt);
	}
});
document.addEventListener('htmx:historyCacheMiss', (event) => {
	htmx.trigger(document.body, 'htmx:abort');
	trackNavRequest(event.detail?.xhr);
});
document.addEventListener('htmx:historyCacheMissLoadError', (event) => {
	const redirect = event.detail.xhr.getResponseHeader('HX-Redirect');
	if (redirect) location.replace(redirect);
});

Alpine.data('backNavigation', () => ({
	back(event) {
		if (event.defaultPrevented || event.button !== 0 || event.ctrlKey ||
			event.metaKey || event.shiftKey || event.altKey) return;
		const navigation = window.navigation;
		// Navigation entries omit other origins. Only fall back when the
		// browser proves there is no previous entry; otherwise use real history.
		event.preventDefault();
		const inAppOnly = event.currentTarget.hasAttribute('data-back-in-app');
		const previous = inAppOnly && navigation?.entries()[navigation.currentEntry?.index - 1];
		if (history.length === 1 || (navigation && !navigation.canGoBack &&
			(inAppOnly || navigation.entries().length === history.length)) ||
			(inAppOnly && previous?.url === 'about:blank')) {
			location.replace(event.currentTarget.href);
			return;
		}
		history.back();
	},
}));

Alpine.data('toast', () => ({
	visible: false,
	message: '',
	type: 'success',
	timeout: null,
	showToastListener: null,
	makeToastListener: null,
	beforeRequestListener: null,
	afterRequestListener: null,
	requestToasts: new WeakMap(),
	showModalError(dialog, message, keepExisting = false) {
		if (!dialog?.open) return false;
		this.visible = false;
		let error = dialog.querySelector('[data-form-error], [data-modal-error]');
		if (!error) {
			error = document.createElement('p');
			error.dataset.modalError = '';
			error.className = 'alert alert-error mb-4 shrink-0';
			const container = dialog.querySelector('form:not([method="dialog"])') ||
				dialog.querySelector('.modal-box') || dialog;
			container.prepend(error);
		}
		if (!keepExisting || !error.textContent.trim()) error.textContent = message;
		error.setAttribute('role', 'alert');
		error.setAttribute('tabindex', '-1');
		error.focus();
		return true;
	},
	show(msg, type = 'success') {
		if (this.timeout) clearTimeout(this.timeout);
		const navbar = document.getElementById('app-navbar');
		this.$el.style.top = `${Math.max(0, navbar?.getBoundingClientRect().bottom || 0) + 12}px`;
		this.message = String(msg);
		this.type = type;
		this.visible = true;
		this.timeout = setTimeout(() => {
			this.visible = false;
		}, 3000);
	},
	get fullAlertClass() {
		const classMap = {
			'success': 'alert-success',
			'error': 'alert-error',
			'warning': 'alert-warning',
			'info': 'alert-info'
		};
		const alertTypeClass = classMap[this.type] || 'alert-success';
		return `alert shadow-lg ${alertTypeClass}`;
	},
	init() {
		this.showToastListener = (e) => {
			const { message, type, source } = e.detail;
			if (type === 'error' && this.showModalError(source?.closest('dialog[open]'), message)) return;
			this.show(message, type);
		};
		this.makeToastListener = (e) => {
			if (e.defaultPrevented) { this.visible = false; return; }
			const { level, message } = e.detail;
			const type = level === 'danger' ? 'error' : level;
			if (type === 'error' && this.showModalError(e.target.closest('dialog[open]'), message)) return;
			this.show(message, type);
		};
		this.beforeRequestListener = (e) => {
			const trigger = e.detail.elt;
			const dialog = trigger.closest('dialog[open]');
			dialog?.querySelector('[data-modal-error]')?.remove();
			this.requestToasts.set(e.detail.xhr, {
				success: trigger.dataset.toastSuccess,
				error: trigger.dataset.toastError,
				dialog,
				formError: dialog?.querySelector('[data-form-error]'),
			});
		};
		this.afterRequestListener = (e) => {
			const messages = this.requestToasts.get(e.detail.xhr) || {};
			this.requestToasts.delete(e.detail.xhr);
			// Server notifications also report denied writes with a 200 response.
			const triggers = e.detail.xhr.getResponseHeader('HX-Trigger')?.trim();
			if (triggers?.startsWith('{') && JSON.parse(triggers).makeToast) return;
			const status = e.detail.xhr.status;
			if ((status >= 400 || status === 0) && this.showModalError(
				messages.dialog, messages.error || 'The request failed. Please try again.',
				messages.formError !== messages.dialog?.querySelector('[data-form-error]'),
			)) return;
			
			if (status >= 200 && status < 400 && messages.success) {
				this.show(messages.success, 'success');
			} else if (status >= 400 && messages.error) {
				this.show(messages.error, 'error');
			}
		};
		window.addEventListener('show-toast', this.showToastListener);
		document.body.addEventListener('makeToast', this.makeToastListener);
		document.body.addEventListener(
			'htmx:beforeRequest',
			this.beforeRequestListener,
		);
		document.body.addEventListener(
			'htmx:afterRequest',
			this.afterRequestListener,
		);
	},
	destroy() {
		if (this.timeout) clearTimeout(this.timeout);
		window.removeEventListener('show-toast', this.showToastListener);
		document.body.removeEventListener('makeToast', this.makeToastListener);
		document.body.removeEventListener(
			'htmx:beforeRequest',
			this.beforeRequestListener,
		);
		document.body.removeEventListener(
			'htmx:afterRequest',
			this.afterRequestListener,
		);
		this.timeout = null;
	}
}));

Alpine.data('projectSaveFeedback', () => ({
	error: '',
	notify(event) {
		if (event.target.closest('dialog[open]')) return;
		if (event.detail.level === 'danger') this.error = event.detail.message;
	},
}));

window.showToast = (msg, type, source) => {
	if (type === undefined) type = 'success';
	window.dispatchEvent(new CustomEvent('show-toast', { detail: { message: msg, type, source } }));
};

Alpine.data('navbar', () => ({
	theme: '',
	init() {
		const serverTheme = this.$el.dataset.userTheme;
		this.theme = serverTheme || localStorage.getItem('theme') || 'mocha';
		document.documentElement.dataset.theme = this.theme;
		localStorage.setItem('theme', this.theme);
		this.$watch('theme', (value) => {
			document.documentElement.dataset.theme = value;
			localStorage.setItem('theme', value);
		});
	},
	closeMenu(menu) {
		if (!menu.open) return;
		menu.open = false;
		this.$nextTick(() => menu.querySelector(':scope > summary')?.focus());
	},
	closeFocusedMenu(event) {
		const target = event.target instanceof Element ? event.target : null;
		const menu = target?.closest('details[data-focus-menu][open]');
		if (!menu) return;
		event.preventDefault();
		event.stopPropagation();
		this.closeMenu(menu);
	},
	closeOutsideMenu(event) {
		const target = event.target instanceof Element ? event.target : null;
		if (!target) return;
		const menus = [...this.$el.querySelectorAll('details[data-focus-menu][open]')]
			.filter((menu) => !menu.contains(target));
		const menu = menus.find((candidate) =>
			!menus.some((other) => other !== candidate && candidate.contains(other)),
		);
		if (menu) this.closeMenu(menu);
	},
}));

function environmentFilter() {
	return {
		environmentSearch: '',
		environmentMatches(element) {
			const name = element.dataset.environmentName || element.textContent;
			return (element.tagName === 'OPTION' && element.value === String(this.environmentID)) || name.toLocaleLowerCase().includes(this.environmentSearch.trim().toLocaleLowerCase());
		},
		hasEnvironmentMatches() {
			return [...this.$root.querySelectorAll('[data-environment-name]')].some(element => this.environmentMatches(element));
		},
	};
}
Alpine.data('environmentFilter', environmentFilter);

Alpine.data('profilePreferences', () => ({
	savedTheme: 'mocha',
	init() {
		this.savedTheme = this.$el.dataset.savedTheme || 'mocha';
		document.documentElement.dataset.theme = this.savedTheme;
		localStorage.setItem('theme', this.savedTheme);
	},
	previewTheme(value) {
		if (value === 'mocha' || value === 'light') {
			document.documentElement.dataset.theme = value;
		}
	},
	destroy() {
		document.documentElement.dataset.theme = this.savedTheme;
	},
}));

Alpine.data('inventorySearch', () => ({
	query: '',
	rowMatches(row) {
		return row.dataset.inventorySearch.toLowerCase().includes(this.query.trim().toLowerCase());
	},
	hasMatches() {
		return [...this.$root.querySelectorAll('[data-inventory-search]')].some(row => this.rowMatches(row));
	},
}));

Alpine.data('deploymentList', () => ({
	compact: localStorage.getItem('deployment-density') !== 'comfortable',
	filtersActive: false,
	dateError: '',
	invalidDateField: '',
	get densityTitle() { return this.compact ? 'Current view: compact' : 'Current view: expanded'; },
	init() { this.updateFilters(); },
	updateFilters() {
		const form = this.$root.querySelector('#deployment-filters');
		const values = new FormData(form);
		this.filtersActive = [...values.values()].some(value => value.trim() !== '');
		const from = values.get('from').trim();
		const to = values.get('to').trim();
		this.invalidDateField = '';
		this.dateError = '';
		if (!validFilterDate(from)) {
			this.invalidDateField = 'from';
			this.dateError = 'Enter a valid From date in YYYY-MM-DD format.';
		} else if (!validFilterDate(to)) {
			this.invalidDateField = 'to';
			this.dateError = 'Enter a valid To date in YYYY-MM-DD format.';
		} else if (from && to && from > to) {
			this.invalidDateField = 'to';
			this.dateError = 'From date must be on or before To date.';
		}
	},
	validateDates(event) {
		this.updateFilters();
		if (!this.dateError) return;
		event.preventDefault();
		if (event.type === 'submit' || event.detail?.requestConfig?.triggeringEvent?.type === 'submit') {
			this.$root.querySelector('#deployment-filters').elements[this.invalidDateField].focus();
		}
	},
	toggleDensity() {
		this.compact = !this.compact;
		localStorage.setItem('deployment-density', this.compact ? 'compact' : 'comfortable');
	},
}));

function validFilterDate(value) {
	if (value === '') return true;
	if (!/^\d{4}-\d{2}-\d{2}$/.test(value)) return false;
	const date = new Date(value + 'T00:00:00Z');
	return !Number.isNaN(date.getTime()) && date.toISOString().slice(0, 10) === value;
}

Alpine.data('rerunConfirmation', () => ({
	pending: null, opener: null, message: '', action: '',
	request(event) {
		const trigger = event.detail?.elt;
		if (!trigger?.matches('[data-rerun-confirm], [data-confirm-action]') || !event.detail.question) return;
		event.preventDefault();
		if (this.$root.open) return;
		this.action = trigger.dataset.confirmAction || '';
		this.opener = trigger.querySelector('button[type="submit"]') || trigger;
		const context = trigger.closest('[data-deployment-target]')?.dataset.deploymentTarget;
		this.message = context ? context + ' ' + event.detail.question : event.detail.question;
		this.pending = () => event.detail.issueRequest(true);
		this.$root.showModal();
	},
	approve() {
		const issue = this.pending;
		this.pending = null;
		this.$root.close();
		if (this.opener?.isConnected) issue?.();
	},
	closed() {
		this.pending = null;
		if (this.opener?.isConnected) this.opener.focus();
	},
}));

Alpine.data('deploymentForm', () => ({
	...environmentFilter(),
	releaseID: '',
	environmentID: '',
	environmentAutoSelected: false,
	loadingRelease: false,
	submitLabel: 'Deploy',
	environmentAlreadyDeployed: false,
	environmentRequiresApproval: false,
	forceVisible: false,
	stepIncludedSummary: '',
	stepExcludedSummary: '',
	stepSelectionError: '',
	get reviewLabel() {
		return this.environmentAlreadyDeployed ? 'Review redeploy' : 'Review deployment';
	},
	init() {
		this.releaseID = this.$root.dataset.releaseId ?? '';
		this.environmentID = this.$root.dataset.environmentId ?? '';
		this.environmentAutoSelected = this.$root.dataset.environmentAutoSelected === 'true';
		this.updateEnvironmentStatus(this.$root.querySelector('#deploy-environment')?.selectedOptions[0]);
		this.updateStepSelection();
	},
	selectAllSteps() {
		for (const box of this.$root.querySelectorAll('[data-step-checkbox]')) {
			box.checked = true;
		}
		this.updateStepSelection();
	},
	updateStepSelection() {
		const container = this.$root.querySelector('[data-step-selection]');
		if (!container) return;
		const boxes = [...container.querySelectorAll('[data-step-checkbox]')];
		const total = boxes.length;
		const protectedStart = Number(container.dataset.protectedStart ?? '-1');
		const included = [];
		const excluded = [];
		const checked = boxes.map(box => box.checked);
		boxes.forEach((box, idx) => {
			const label = `Step ${idx + 1} (${box.dataset.stepName || ''})`;
			if (box.checked) included.push(label);
			else excluded.push(label);
		});
		this.stepIncludedSummary = `Included (${included.length} of ${total}): ${included.length ? included.join(', ') : 'None'}`;
		this.stepExcludedSummary = `Excluded (${excluded.length}): ${excluded.length ? excluded.join(', ') : 'None'}`;
		this.stepSelectionError = '';
		if (included.length === 0) {
			this.stepSelectionError = 'Select at least one release step.';
			return;
		}
		const protectedSteps = protectedStart >= 0 ? checked.slice(protectedStart) : [];
		if (protectedSteps.includes(true) && protectedSteps.includes(false)) {
			this.stepSelectionError = `Steps ${protectedStart + 1} through ${total} form a protected artifact approval segment and must be included or excluded together.`;
			return;
		}
		const firstExcluded = checked.indexOf(false);
		if (firstExcluded === -1) return;
		const dependent = boxes.findIndex((box, i) =>
			i > firstExcluded && box.checked && box.dataset.requiresStaging !== 'false');
		if (dependent !== -1) {
			this.stepSelectionError = `Step ${dependent + 1} (${boxes[dependent].dataset.stepName || ''}) requires staging files from earlier excluded steps.`;
		}
	},
	environmentSearchSummary() {
		const options = [...this.$root.querySelector('#deploy-environment').options]
			.filter(option => option.value && (option.dataset.gate !== 'forceable' || this.forceVisible));
		const query = this.environmentSearch.trim().toLocaleLowerCase();
		const matches = options.filter(option => option.textContent.toLocaleLowerCase().includes(query)).length;
		return `${matches} of ${options.length} match`;
	},
	releaseChanged() {
		this.loadingRelease = true;
		const address = new URL(window.location.href);
		address.searchParams.set('release_id', this.releaseID);
		if (address.searchParams.get('operation') === 'argocd') {
			if (this.environmentID && !this.environmentAutoSelected) {
				address.searchParams.set('environment_id', this.environmentID);
			} else {
				address.searchParams.delete('environment_id');
			}
		} else {
			address.searchParams.delete('environment_id');
		}
		const link = this.$refs.releaseNav;
		if (link && document.getElementById('page-content')) {
			link.setAttribute('href', address.href);
			htmx.process(link);
			link.click();
			return;
		}
		window.location.href = address.href;
	},
	releaseLoadFailed(event) {
		event?.preventDefault();
		this.releaseID = this.$root.dataset.releaseId ?? '';
		this.loadingRelease = false;
		window.showToast('Could not load the release. Try again.', 'error');
	},
	environmentChanged(event) {
		this.environmentID = event.currentTarget.value;
		this.environmentAutoSelected = false;
		this.updateEnvironmentStatus(event.currentTarget.selectedOptions[0]);
	},
	updateEnvironmentStatus(option) {
		this.environmentAlreadyDeployed = option?.dataset.gate === 'already-deployed';
		this.environmentRequiresApproval = option?.dataset.requiresApproval === 'true';
		this.submitLabel = this.environmentRequiresApproval
			? 'Request Approval'
			: 'Deploy';
	},
	forceChanged(event) {
		this.forceVisible = event.currentTarget.checked;
	},
}));

const argoAgeFormat = new Intl.RelativeTimeFormat('en', { style: 'short' });

Alpine.data('argoObservationTime', () => ({
	age: '',
	timer: null,
	init() {
		this.updateAge();
		this.timer = setInterval(() => this.updateAge(), 15000);
	},
	destroy() {
		clearInterval(this.timer);
	},
	updateAge() {
		const minutes = Math.max(0, Math.floor((Date.now() - Date.parse(this.$el.dateTime)) / 60000));
		if (minutes === 0) {
			this.age = 'just now';
			return;
		}
		const units = [['day', 1440], ['hour', 60], ['minute', 1]];
		const [unit, size] = units.find(([, size]) => minutes >= size);
		this.age = argoAgeFormat.format(-Math.floor(minutes / size), unit);
	},
}));

Alpine.data('stepPlacement', (executionTarget = 'local', agentLabel = '', agentExecutionMode = 'host', kind = 'script') => ({
 kind: kind || 'script',
 changeKind() {
 if (this.kind === 'ansible') { this.executionTarget = 'local'; this.agentExecutionMode = 'host'; this.agentLabel = ''; }
 },
	executionTarget,
	agentLabel,
	agentExecutionMode: agentExecutionMode || 'host',
	get usesContainer() {
		return this.executionTarget === 'local' || this.agentExecutionMode === 'container';
	},
}));

Alpine.data('runbookRetry', () => ({
	confirm(event) {
		if (!window.confirm(this.$el.dataset.confirm)) event.preventDefault();
	},
}));

Alpine.data('runbookEditor', () => ({
	steps: [],
	nextStepID: 0,
	draft: null,
	editingID: null,
	opener: null,
	init() {
		this.steps = JSON.parse(this.$el.dataset.steps);
		for (const step of this.steps) {
			step.editorID = this.nextStepID++;
			step.network_mode ||= '';
			step.agent_execution_mode ||= 'host';
			step.agent_selectors_text = (step.agent_selectors || []).join(', ');
			step.variable_names_text = (step.variable_names || []).join(', ');
		}
	},
	moveStep(index, offset) {
		const other = index + offset;
		[this.steps[index], this.steps[other]] = [this.steps[other], this.steps[index]];
	},
	removeStep(index) {
		this.steps.splice(index, 1);
	},
	usesContainer(step) {
		return step.execution_target === 'local' || step.agent_execution_mode === 'container';
	},
	changeTarget() {
		this.draft.network_mode = '';
		if (this.draft.execution_target === 'local') this.draft.agent_execution_mode = 'host';
	},
	addStep() {
		this.openStep({
			editorID: this.nextStepID++,
			name: '', script_body: '', interpreter: 'bash', timeout_seconds: 0,
			max_retries: 0, execution_target: 'local', agent_selectors_text: '',
			agent_execution_mode: 'host',
			container_image: '', network_mode: '', variable_names_text: '',
		});
	},
	editStep(step) { this.openStep({ ...step }, step.editorID); },
	openStep(draft, editingID = null) {
		this.draft = draft;
		this.editingID = editingID;
		this.opener = document.activeElement;
		this.$nextTick(() => {
			this.$refs.stepDialog.showModal();
			focusFormField(this.$refs.stepDialog.querySelector('input'));
		});
	},
	saveStep() {
		const step = { ...this.draft };
		if (!this.usesContainer(step)) step.container_image = '';
		if (step.execution_target === 'agent') step.network_mode = '';
		else { step.agent_selectors_text = ''; step.agent_execution_mode = 'host'; }
		if (this.editingID === null) this.steps.push(step);
		else this.steps.splice(this.steps.findIndex(item => item.editorID === this.editingID), 1, step);
		this.$refs.stepDialog.close();
	},
	deleteStep() {
		if (!confirm('Remove this step from the new version?')) return;
		this.removeStep(this.steps.findIndex(step => step.editorID === this.editingID));
		this.$refs.stepDialog.close();
	},
	stepClosed() { if (!this.$refs.stepDialog.open) this.opener?.focus(); },
	destroy() { this.$refs.stepDialog?.close(); },
}));

const setFade = (el, attr, on) => el && (on ? el.setAttribute(attr, '') : el.removeAttribute(attr));

Alpine.data('projectSubnav', () => ({
	_ro: null,
	_ptr: false,
	_lastW: 0,
	init() {
		this.$nextTick(() => {
			const strip = this.$el.querySelector('[data-project-subnav-tabs]');
			if (!strip) return;
			this._lastW = strip.clientWidth;
			this.scrollActive();
			this.updateFades();
			strip.addEventListener('scroll', () => this.updateFades(), { passive: true });
			this.$refs.more?.querySelector('[data-project-more-scroll]')
				?.addEventListener('scroll', () => this.updateMenuFade(), { passive: true });
			if (typeof ResizeObserver !== 'undefined') {
				this._ro = new ResizeObserver(() => {
					if (strip.clientWidth !== this._lastW) {
						this._lastW = strip.clientWidth;
						this.scrollActive();
					}
					this.updateFades();
					this.updateMenuFade();
				});
				this._ro.observe(strip);
			}
		});
	},
	destroy() { this._ro?.disconnect(); },
	scrollActive() {
		const strip = this.$el.querySelector('[data-project-subnav-tabs]');
		const active = strip?.querySelector('[aria-current="page"]');
		if (!strip || !active) return;
		const left = active.offsetLeft - strip.offsetLeft;
		const right = left + active.offsetWidth;
		if (left < strip.scrollLeft + 36) strip.scrollLeft = Math.max(0, left - 36);
		else if (right > strip.scrollLeft + strip.clientWidth - 36) strip.scrollLeft = right - strip.clientWidth + 36;
	},
	updateFades() {
		const s = this.$el.querySelector('[data-project-subnav-tabs]');
		if (!s) return;
		const max = s.scrollWidth - s.clientWidth;
		setFade(s, 'data-fade-left', max > 2 && s.scrollLeft > 2);
		setFade(s, 'data-fade-right', max > 2 && s.scrollLeft < max - 2);
	},
	updateMenuFade() {
		const p = this.$refs.more?.querySelector('[data-project-more-scroll]');
		setFade(p, 'data-menu-fade-bottom', Boolean(this.$refs.more?.open && p && p.scrollHeight - p.clientHeight > 2 && p.scrollTop < p.scrollHeight - p.clientHeight - 2));
	},
	onMenuToggle() { this.$nextTick(() => this.updateMenuFade()); },
	onMenuPointerDown() { this._ptr = true; setTimeout(() => { this._ptr = false; }, 0); },
	close(restore) {
		const m = this.$refs.more;
		if (!m?.open) return;
		m.open = false;
		if (restore) this.$nextTick(() => m.querySelector(':scope > summary')?.focus());
	},
	closeOnEscape(e) {
		if (!this.$refs.more?.open || document.querySelector('dialog[open]')) return;
		e.preventDefault(); e.stopPropagation(); this.close(true);
	},
	closeOnFocusOut(e) {
		const m = this.$refs.more;
		if (!m?.open || (e.relatedTarget && m.contains(e.relatedTarget)) || (!e.relatedTarget && this._ptr)) return;
		this.close(false);
	},
	onMenuKeydown(e) {
		const m = this.$refs.more;
		const keys = ['ArrowDown', 'ArrowUp', 'Home', 'End'];
		if (!m?.open || !keys.includes(e.key)) return;
		const items = [...m.querySelectorAll('a')].filter((a) => a.offsetParent !== null);
		if (!items.length) return;
		e.preventDefault();
		const idx = items.indexOf(document.activeElement);
		if (e.key === 'Home') { items[0].focus(); return; }
		if (e.key === 'End') { items[items.length - 1].focus(); return; }
		const step = e.key === 'ArrowDown' ? 1 : -1;
		items[idx === -1 ? (step > 0 ? 0 : items.length - 1) : (idx + step + items.length) % items.length].focus();
	},
	closeOutside(e) {
		if (this.$refs.more?.open && e.target instanceof Element && !this.$refs.more.contains(e.target)) this.close(false);
	},
	closeForLink(e) {
		if (e.target instanceof Element && e.target.closest('a')) this.close(false);
	},
}));

Alpine.data('projectGroupWorkspace', () => ({
	selected: [],
	projectIDs: [],
	destination: null,
	error: '',
	busy: false,
	moved: 0,
	total: 0,
	opener: null,
	request: null,
	disposed: false,
	init() {
		this.projectIDs = [...this.$el.querySelectorAll('[data-project-move]')]
			.map(input => input.value);
		if (matchMedia('(max-width: 767px)').matches) {
			this.$nextTick(() => this.$el.querySelector('[aria-current="page"]')
				?.scrollIntoView({ block: 'nearest', inline: 'nearest' }));
		}
	},
	get allSelected() {
		return this.projectIDs.length > 0 && this.selected.length === this.projectIDs.length;
	},
	get partlySelected() { return this.selected.length > 0 && !this.allSelected; },
	get selectionLabel() {
		return `${this.selected.length} project${this.selected.length === 1 ? '' : 's'} selected`;
	},
	get moveLabel() { return this.busy ? `Moving ${this.moved} of ${this.total}…` : 'Move projects'; },
	selectAll(event) { this.selected = event.currentTarget.checked ? [...this.projectIDs] : []; },
	clearSelection() {
		this.selected = [];
		this.$nextTick(() => this.$refs.selectAll?.focus());
	},
	showDialog(name, field) {
		this.opener = document.activeElement;
		if (this.$refs.groupActions?.open) {
			this.$refs.groupActions.open = false;
			this.opener = this.$refs.groupActions.querySelector('summary');
		}
		this.$refs[name].showModal();
		focusFormField(this.$refs[field]);
	},
	openMove() {
		this.destination = null;
		this.error = '';
		this.showDialog('moveDialog');
	},
	closeDialog(event) {
		if (!this.busy) event.currentTarget.closest('dialog').close();
	},
	dialogClosed(event) {
		if (!event.target.open && this.opener?.isConnected) {
			this.opener.focus({ preventScroll: true });
		}
	},
	cancelMove(event) { if (this.busy) event.preventDefault(); },
	closeWorkspace() { if (!this.busy) this.$el.closest('dialog').close(); },
	groupSaved(event) {
		this.$dispatch('project-groups-changed');
		this.reloadProjects(event.detail.url);
	},
	groupFailed(event) {
		const error = event.detail.elt.querySelector('[data-group-error]');
		if (!error) return;
		error.textContent = event.detail.xhr.status === 409
			? 'A group with this name already exists.'
			: 'Could not save this group. Check the name and try again.';
		error.hidden = false;
		error.focus();
	},
	reloadProjects(url = this.$root.dataset.workspaceUrl) {
		if (this.$root.dataset.groupDialog === 'true') {
			void htmx.ajax('GET', url, {
				target: '#project-edit-content',
				select: '[data-group-workspace]',
				swap: 'innerHTML',
				headers: { 'X-Group-Dialog': 'true' },
			});
		} else window.location.reload();
	},
	async moveProjects() {
		if (this.busy || this.destination === null || this.selected.length === 0) return;
		this.busy = true;
		this.error = '';
		this.moved = 0;
		this.total = this.selected.length;
		this.request = new AbortController();
		this.$dispatch('project-groups-changed');
		for (const id of this.selected) {
			if (this.disposed) break;
			try {
				const response = await fetch(`/projects/${id}/group`, {
					method: 'POST',
					signal: this.request.signal,
					headers: {
						'HX-Request': 'true',
						'X-CSRF-Token': document.querySelector('meta[name="csrf-token"]').content,
					},
					body: new URLSearchParams({ group_id: this.destination }),
				});
				if (response.status !== 204) throw new Error('Move not confirmed');
			} catch {
				if (!this.disposed) {
					this.error = `Moved ${this.moved} of ${this.total} projects. The remaining moves could not be confirmed. Reload projects to check their groups.`;
				}
				break;
			}
			this.selected = this.selected.filter(value => value !== id);
			this.moved++;
		}
		this.busy = false;
		if (this.disposed) return;
		if (this.selected.length === 0) this.reloadProjects();
		else this.$nextTick(() => this.$refs.moveError.focus());
	},
	destroy() {
		this.disposed = true;
		this.request?.abort();
		for (const dialog of this.$el.querySelectorAll('dialog')) dialog.close();
	},
}));

Alpine.data('tokenGrantFields', () => ({
	scope: 'global',
	executeCoverage: 'scoped',
	projects: [],
	selected: [],
	pinnedGrants: [],
	query: '',
	init() {
		this.scope = this.$el.dataset.scope || 'global';
		this.executeCoverage = this.$el.dataset.executeCoverage || 'scoped';
		const inputs = [...this.$el.querySelectorAll('input[name="project_ids"]')];
		this.projects = inputs.map(input => ({ id: input.value, name: input.dataset.projectName }));
		this.selected = inputs.filter(input => input.checked).map(input => input.value);
		try {
			const parsed = JSON.parse(this.$el.dataset.pinnedGrants || '[]');
			if (Array.isArray(parsed)) this.pinnedGrants = parsed;
		} catch {
			this.pinnedGrants = [];
		}
	},
	get isExecute() { return this.scope === 'execute'; },
	get isPinnedExecute() { return this.isExecute && this.executeCoverage === 'pinned'; },
	get showExecuteTargets() { return this.isExecute && this.executeCoverage !== 'pinned'; },
	get showProjects() {
		return this.scope === 'scoped' || (this.isExecute && this.executeCoverage === 'scoped');
	},
	get expiryHelp() {
		return this.isExecute ? 'Required for execute-only tokens' : 'Optional';
	},
	get selectionLabel() { return `${this.selected.length} selected`; },
	get selectedNames() {
		return this.projects.filter(project => this.selected.includes(project.id))
			.map(project => project.name).join(', ') || 'No projects selected.';
	},
	addPinnedGrant() {
		const versionEl = this.$refs.pinnedVersion;
		const envEl = this.$refs.pinnedEnv;
		if (!versionEl?.value || !envEl?.value) return;
		const [projectID, runbookID, versionID] = versionEl.value.split(':');
		const envID = envEl.value;
		const value = `${projectID}:${envID}:${runbookID}:${versionID}`;
		if (this.pinnedGrants.some(g => g.value === value)) return;
		const verLabel = versionEl.selectedOptions[0]?.textContent?.trim() || versionEl.value;
		const envLabel = envEl.selectedOptions[0]?.textContent?.trim() || envID;
		this.pinnedGrants.push({ value, label: `${verLabel} @ ${envLabel}` });
	},
	removePinnedGrant(value) {
		this.pinnedGrants = this.pinnedGrants.filter(g => g.value !== value);
	},
	matches(name) { return name.toLowerCase().includes(this.query.trim().toLowerCase()); },
	get hasMatches() { return this.projects.some(project => this.matches(project.name)); },
	openProjects() {
		this.query = '';
		this.$refs.projectDialog.showModal();
		focusFormField(this.$refs.projectSearch);
	},
	closeProjects() { this.$refs.projectDialog.close(); },
	projectsClosed() {
		this.query = '';
		if (this.$refs.projectButton?.isConnected) this.$refs.projectButton.focus({ preventScroll: true });
	},
	clearProjects() { this.selected = []; },
	destroy() { this.$refs.projectDialog?.close(); },
}));

Alpine.data('memberRoleEditor', () => ({
	editing: false,
	error: '',
	edit() {
		this.error = '';
		this.editing = true;
		this.$nextTick(() => focusFormField(this.$refs.role));
	},
	cancel() {
		this.editing = false;
		this.error = '';
		this.$refs.roleForm.reset();
		this.$nextTick(() => this.$refs.editButton.focus());
	},
	notify(event) {
		if (this.editing && event.detail.level === 'danger') {
			this.error = event.detail.message;
			if (event.target.closest('dialog[open]')) {
				event.preventDefault();
				this.$nextTick(() => requestAnimationFrame(() => this.$refs.roleError.focus()));
			}
		}
	},
}));

Alpine.data('formDialogHost', () => ({
	opener: null,
	groupsDirty: false,
	rememberOpener(event) { this.opener = event.currentTarget; },
	afterSettle(event) {
		if (event.detail?.target?.id !== 'project-edit-content' ||
			!this.$refs.content?.firstElementChild) return;
		const title = this.$refs.content.querySelector('.page-header h1')?.textContent.trim();
		if (title) this.$refs.dialog.setAttribute('aria-label', title);
		if (!this.$refs.dialog.open) this.$refs.dialog.showModal();
		const error = this.$refs.content.querySelector('[data-form-error]');
		const invalidField = this.$refs.content.querySelector('[aria-invalid="true"]');
		const errorTarget = error?.dataset.formError === 'summary' ? error : invalidField || error;
		if (errorTarget) errorTarget.focus();
		else focusFormField(this.$refs.content.querySelector('input[name="email"], input[name="name"]'));
	},
	beforeSwap(event) {
		if (!this.$refs.dialog?.open || event.detail.xhr.status !== 422 ||
			event.detail.xhr.getResponseHeader('HX-Retarget') !== '#project-edit-content') return;
		event.detail.target = this.$refs.content;
		event.detail.swapOverride = 'innerHTML';
		event.detail.shouldSwap = true;
		event.detail.isError = false;
	},
	backClicked(event) {
		if (!event.target.closest('[x-data="backNavigation"], [data-form-cancel]')) return;
		event.preventDefault();
		event.stopImmediatePropagation();
		this.$refs.dialog.close();
	},
	closed() {
		for (const child of this.$refs.content.children) Alpine.destroyTree(child);
		this.$refs.content.replaceChildren();
		(this.opener?.isConnected ? this.opener : this.$refs.editButton)?.focus();
		this.opener = null;
		if (this.groupsDirty) {
			this.groupsDirty = false;
			void htmx.ajax('GET', location.pathname + location.search, {
				target: '#projects-list', select: '#projects-list', swap: 'outerHTML',
			}).then(() => document.querySelector('[data-manage-groups]')?.focus());
		}
	},
	saved() { this.$refs.editButton?.focus(); },
	destroy() { this.$refs.dialog?.close(); },
}));

Alpine.data('stepFormHost', () => ({
	editOpener: null,
	beforeSwap(event) {
		if (event.detail.xhr.status !== 422 ||
			event.detail.xhr.getResponseHeader('HX-Retarget') !== '#step-edit-content') return;
		event.detail.shouldSwap = true;
		event.detail.isError = false;
	},
	afterSwap(event) {
		if (event.detail?.target?.id === 'step-list' && this.$refs.stepEditDialog?.open) {
			this.$refs.stepEditDialog.close();
		}
	},
	afterSettle(event) {
		if (event.detail?.target?.id !== 'step-edit-content') return;
		const dialog = this.$refs.stepEditDialog;
		if (this.$refs.stepEditContent.querySelector('[data-step-add-form]')) {
			this.editOpener = this.$refs.addStepButton;
		}
		if (!dialog.open) dialog.showModal();
		this.$nextTick(() => {
			const error = this.$refs.stepEditContent.querySelector('[data-form-error]');
			if (error) error.focus();
			else focusFormField(this.$refs.stepEditContent.querySelector('input[name="name"]'));
		});
	},
	editClosed(event) {
		if (event.target !== this.$refs.stepEditDialog || this.$refs.stepEditDialog.open) return;
		const content = this.$refs.stepEditContent;
		if (!content.hasChildNodes()) return;
		for (const child of content.children) Alpine.destroyTree(child);
		content.replaceChildren();
		const opener = this.editOpener;
		this.editOpener = null;
		const replacement = [...this.$root.querySelectorAll('[data-step-action="edit"]')]
			.find(button => button.getAttribute('hx-get') === opener?.getAttribute('hx-get') && button.getClientRects().length);
		(opener?.isConnected ? opener : replacement ||
			[...this.$root.querySelectorAll('[data-step-action="edit"]')].find(button => button.getClientRects().length) ||
			this.$refs.addStepButton)?.focus();
	},
	add(event) {
		if (event.detail?.listURL) {
			void htmx.ajax('GET', event.detail.listURL, {
				target: '#step-list',
				swap: 'innerHTML',
			});
		}
	},
	// step-form-add, step-form-cancel, and step-form-edit are the host contract.
	handleEvent(event) {
		switch (event.type) {
			case 'step-form-add':
				this.add(event);
				break;
			case 'step-form-cancel':
				if (event.target.closest('#step-edit-dialog')) {
					this.$refs.stepEditDialog.close();
					break;
				}
				break;
			case 'step-form-edit':
				this.editOpener = event.target;
				break;
		}
	},
}));

Alpine.data('stepEditor', () => ({
	script: '',
	diagnostics: [],
	lineNumbers: '1',
	modalOpen: false,
	timer: null,
	request: null,
	destroyed: false,
	init() {
		this.input({ currentTarget: this.$refs.textarea });
	},
	input(event) {
		if (this.destroyed) return;
		this.script = event.currentTarget.value;
		const count = this.script.split('\n').length;
		this.lineNumbers = Array.from(
			{ length: count },
			(_, index) => index + 1,
		).join('\n');
		if (this.timer) clearTimeout(this.timer);
		if (this.request) this.request.abort();
		if (!this.script.trim()) {
			this.timer = null;
			this.request = null;
			this.diagnostics = [];
			return;
		}
		this.timer = setTimeout(async () => {
			this.timer = null;
			const request = new AbortController();
			this.request = request;
			try {
				const response = await fetch('/api/lint', {
					method: 'POST',
					headers: { 'Content-Type': 'application/json' },
					body: JSON.stringify({ script: this.script }),
					signal: request.signal,
				});
				const data = await response.json();
				if (!this.destroyed && this.request === request) {
					this.diagnostics = data.diagnostics || [];
				}
			} catch (error) {
				if (!this.destroyed && error.name !== 'AbortError') {
					this.diagnostics = [];
				}
			} finally {
				if (this.request === request) this.request = null;
			}
		}, 300);
	},
	scroll(event) {
		const gutter = event.currentTarget === this.$refs.modalTextarea
			? this.$refs.modalGutter
			: this.$refs.gutter;
		gutter.scrollTop = event.currentTarget.scrollTop;
	},
	fullscreen() {
		this.modalOpen = true;
		this.$nextTick(() => {
			this.$refs.modal.showModal();
			focusFormField(this.$refs.modalTextarea);
		});
	},
	destroy() {
		this.destroyed = true;
		if (this.timer) clearTimeout(this.timer);
		if (this.request) this.request.abort();
		this.timer = null;
		this.request = null;
	},
}));

Alpine.data('variablesPage', () => createVariablesPage(focusFormField));
Alpine.data('stepVariables', () => createStepVariables(focusFormField));

registerLogComponents(Alpine);

function base64URLToBuffer(value) {
	const padded = value.replaceAll('-', '+').replaceAll('_', '/').padEnd(
		value.length + ((4 - (value.length % 4)) % 4),
		'=',
	);
	const binary = window.atob(padded);
	const bytes = new Uint8Array(binary.length);
	for (let index = 0; index < binary.length; index += 1) {
		bytes[index] = binary.charCodeAt(index);
	}
	return bytes.buffer;
}

function bufferToBase64URL(buffer) {
	const bytes = new Uint8Array(buffer);
	let binary = '';
	for (const byte of bytes) binary += String.fromCharCode(byte);
	return window.btoa(binary).replaceAll('+', '-').replaceAll('/', '_').replace(/=+$/, '');
}

function publicKeyOptions(options, creation) {
	const publicKey = { ...(options.publicKey || options) };
	publicKey.challenge = base64URLToBuffer(publicKey.challenge);
	if (creation) {
		publicKey.user = { ...publicKey.user, id: base64URLToBuffer(publicKey.user.id) };
		publicKey.excludeCredentials = (publicKey.excludeCredentials || []).map((credential) => ({
			...credential,
			id: base64URLToBuffer(credential.id),
		}));
	} else {
		publicKey.allowCredentials = (publicKey.allowCredentials || []).map((credential) => ({
			...credential,
			id: base64URLToBuffer(credential.id),
		}));
	}
	return { publicKey };
}

function credentialJSON(credential) {
	const response = {
		clientDataJSON: bufferToBase64URL(credential.response.clientDataJSON),
	};
	if (credential.response.attestationObject) {
		response.attestationObject = bufferToBase64URL(credential.response.attestationObject);
	} else {
		response.authenticatorData = bufferToBase64URL(credential.response.authenticatorData);
		response.signature = bufferToBase64URL(credential.response.signature);
		response.userHandle = credential.response.userHandle
			? bufferToBase64URL(credential.response.userHandle)
			: null;
	}
	return {
		id: credential.id,
		rawId: bufferToBase64URL(credential.rawId),
		type: credential.type,
		response,
		clientExtensionResults: credential.getClientExtensionResults(),
		authenticatorAttachment: credential.authenticatorAttachment,
	};
}

function webauthnStatus(element, message, error = false) {
	const status = element.closest('[data-webauthn-container]')?.querySelector('[data-webauthn-status]') ||
		element.parentElement?.querySelector('[data-webauthn-status]');
	if (!status) return;
	status.textContent = message;
	status.setAttribute('role', error ? 'alert' : 'status');
	status.className = error ? 'text-sm text-error' : 'text-sm';
}

function webauthnError(error) {
	if (error?.name === 'AbortError') {
		return 'Passkey request was cancelled. Use an authenticator or recovery code instead.';
	}
	if (error?.name === 'NotAllowedError') {
		return 'Passkey verification was not completed. Use an authenticator or recovery code instead.';
	}
	return 'Passkeys are unavailable. Use an authenticator or recovery code instead.';
}

async function webauthnFetch(url, options) {
	const response = await fetch(url, { credentials: 'same-origin', ...options });
	if (!response.ok) throw new Error('WebAuthn request failed');
	return response;
}

function csrfValue(element) {
	return element.closest('form')?.querySelector('[name="csrf_token"]')?.value ||
		document.querySelector('[name="csrf_token"]')?.value || '';
}

function challengeHeaders(token, csrf) {
	return {
		'Content-Type': 'application/json',
		'X-MFA-Challenge': token,
		'X-MFA-Challenge-CSRF': csrf,
	};
}

async function followWebAuthnResponse(response, element) {
	const contentType = response.headers.get('Content-Type') || '';
	if (!contentType.includes('application/json')) {
		window.location.assign(response.url);
		return;
	}
	const result = await response.json();
	if (result.redirect) {
		window.location.assign(result.redirect);
		return;
	}
	if (result.recovery_codes) {
		const recovery = element.closest('[data-webauthn-container]')?.querySelector('[data-webauthn-recovery]');
		if (recovery) {
			recovery.replaceChildren();
			const heading = document.createElement('p');
			heading.textContent = 'Save these recovery codes. They will not be shown again.';
			const codes = document.createElement('ul');
			codes.className = 'grid grid-cols-2 gap-2 font-mono';
			for (const code of result.recovery_codes) {
				const item = document.createElement('li');
				item.className = 'recovery-code bg-base-300 p-2 rounded';
				item.textContent = code;
				codes.append(item);
			}
			recovery.append(heading, codes);
		}
	}
	webauthnStatus(element, 'Passkey added.', false);
}

async function registerPasskey(event, form) {
	event.preventDefault();
	if (!window.PublicKeyCredential || !navigator.credentials) {
		webauthnStatus(form, webauthnError(), true);
		return;
	}
	const submit = form.querySelector('[type="submit"]');
	submit.disabled = true;
	try {
		const body = new URLSearchParams(new FormData(form));
		const begin = await webauthnFetch(form.action, {
			method: 'POST',
			headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
			body,
		});
		const ceremony = await begin.json();
		const credential = await navigator.credentials.create(publicKeyOptions(ceremony.options, true));
		const finish = await webauthnFetch(form.dataset.webauthnFinish, {
			method: 'POST',
			headers: {
				'X-CSRF-Token': csrfValue(form),
				...challengeHeaders(ceremony.token, ceremony.csrf),
			},
			body: JSON.stringify(credentialJSON(credential)),
		});
		await followWebAuthnResponse(finish, form);
	} catch (error) {
		webauthnStatus(form, webauthnError(error), true);
	} finally {
		submit.disabled = false;
	}
}

async function authenticatePasskey(event, button) {
	event.preventDefault();
	if (!window.PublicKeyCredential || !navigator.credentials) {
		webauthnStatus(button, webauthnError(), true);
		return;
	}
	button.disabled = true;
	try {
		const csrf = csrfValue(button);
		const token = button.dataset.webauthnToken || document.querySelector('[name="challenge_token"]')?.value;
		const challengeCSRF = button.dataset.webauthnChallengeCsrf || document.querySelector('[name="challenge_csrf"]')?.value;
		const headers = { 'X-CSRF-Token': csrf };
		if (token && challengeCSRF) Object.assign(headers, challengeHeaders(token, challengeCSRF));
		const begin = await webauthnFetch(button.dataset.webauthnBegin, {
			method: 'POST',
			headers,
		});
		const options = await begin.json();
		const credential = await navigator.credentials.get(publicKeyOptions(options, false));
		const finish = await webauthnFetch(button.dataset.webauthnFinish, {
			method: 'POST',
			headers: {
				'X-CSRF-Token': csrf,
				...challengeHeaders(token, challengeCSRF),
			},
			body: JSON.stringify(credentialJSON(credential)),
		});
		await followWebAuthnResponse(finish, button);
	} catch (error) {
		webauthnStatus(button, webauthnError(error), true);
	} finally {
		button.disabled = false;
	}
}

document.addEventListener('submit', (event) => {
	const target = event.target;
	if (!(target instanceof Element)) return;
	const form = target.closest('[data-webauthn-register]');
	if (!(form instanceof HTMLFormElement)) return;
	void registerPasskey(event, form);
});
document.addEventListener('click', (event) => {
	const target = event.target;
	if (!(target instanceof Element)) return;
	const button = target.closest('[data-webauthn-authenticate]');
	if (!(button instanceof HTMLButtonElement)) return;
	void authenticatePasskey(event, button);
});

const securityConfirmationOpeners = new WeakMap();

function registerSecurityConfirmation(prefix) {
	const dialogAttribute = `data-${prefix}-dialog`;
	const dialogSelector = `[data-${prefix}-confirmation-dialog]`;
	const isDialog = (element) => typeof HTMLDialogElement !== 'undefined' &&
		element instanceof HTMLDialogElement && element.matches(dialogSelector);

	document.addEventListener('submit', (event) => {
		const form = event.target;
		if (!(form instanceof HTMLFormElement)) return;
		if (form.matches(`[${dialogAttribute}]`)) {
			const dialog = document.getElementById(form.getAttribute(dialogAttribute));
			if (!isDialog(dialog) || typeof dialog.showModal !== 'function') return;
			event.preventDefault();
			if (dialog.open) return;
			const opener = form.querySelector(`[data-${prefix}-opener]`);
			if (opener instanceof HTMLElement) securityConfirmationOpeners.set(dialog, opener);
			dialog.showModal();
			return;
		}
		if (!form.matches(`[data-${prefix}-confirmation]`)) return;
		if (form.dataset.submitting === 'true') {
			event.preventDefault();
			return;
		}
		form.dataset.submitting = 'true';
		const submit = document.querySelector(`[form="${form.id}"]`);
		if (submit instanceof HTMLButtonElement) submit.disabled = true;
	});

	document.addEventListener('close', (event) => {
		const dialog = event.target;
		if (!isDialog(dialog)) return;
		const opener = securityConfirmationOpeners.get(dialog);
		securityConfirmationOpeners.delete(dialog);
		if (opener?.isConnected) opener.focus();
	}, true);

	document.addEventListener('cancel', (event) => {
		const dialog = event.target;
		if (!isDialog(dialog)) return;
		event.preventDefault();
		if (dialog.open) dialog.close();
	}, true);

	document.addEventListener('click', (event) => {
		const target = event.target;
		if (!(target instanceof Element)) return;
		if (isDialog(target)) {
			target.close();
			return;
		}
		const button = target.closest(`[data-${prefix}-confirm]`);
		if (!(button instanceof HTMLButtonElement)) return;
		if (button.dataset.submitting === 'true') {
			event.preventDefault();
			return;
		}
		button.dataset.submitting = 'true';
	});
}

registerSecurityConfirmation('mfa-reset');
registerSecurityConfirmation('passkey-delete');
registerSecurityConfirmation('security-disable');

Alpine.data('terraformPlanDiff', () => ({
	hideUnchangedResources: false,
	showUnchangedAttrs: false,
	unchangedResourcesCount: 0,
	init() {
		this.hideUnchangedResources =
			this.$root.dataset.hideUnchangedDefault === 'true';
		this.unchangedResourcesCount = Number(
			this.$root.dataset.unchangedResources || 0,
		);
	},
	get unchangedResourcesLabel() {
		const count = this.unchangedResourcesCount;
		return this.hideUnchangedResources
			? `Show ${count} unchanged`
			: `Hide ${count} unchanged`;
	},
	get unchangedAttrsLabel() {
		return this.showUnchangedAttrs
			? 'Hide unchanged fields'
			: 'Show unchanged fields';
	},
	toggleUnchangedResources() {
		this.hideUnchangedResources = !this.hideUnchangedResources;
		this.syncUnchangedAttrs();
	},
	visibleUnchangedDisclosures() {
		return [
			...this.$root.querySelectorAll('details[data-terraform-unchanged]'),
		].filter(
			(details) =>
				!this.hideUnchangedResources ||
				!details.closest('[data-terraform-resource-unchanged]'),
		);
	},
	toggleUnchangedAttrs() {
		this.showUnchangedAttrs = !this.showUnchangedAttrs;
		for (const details of this.$root.querySelectorAll(
			'details[data-terraform-unchanged]',
		)) {
			details.open = this.showUnchangedAttrs;
		}
	},
	syncUnchangedAttrs() {
		const disclosures = this.visibleUnchangedDisclosures();
		this.showUnchangedAttrs =
			disclosures.length > 0 && disclosures.every((details) => details.open);
	},
}));

Alpine.start()
