const maxSetupBytes = 256 * 1024;

function setupFields(setup) {
	const fields = {
		url: setup?.url,
		argo_project: setup?.project,
		app_namespace: setup?.app_namespace,
		application: setup?.application,
		destination_server: setup?.destination?.server,
		destination_namespace: setup?.destination?.namespace,
	};
	if (Object.values(fields).some(value => typeof value !== 'string' || !value.trim())) {
		throw new Error('Missing setup fields');
	}
	if (setup.ca !== undefined && typeof setup.ca !== 'string') {
		throw new Error('Invalid CA certificate');
	}
	return { ...fields, ca: setup.ca ?? '' };
}

export async function importArgoSetup(event) {
	const input = event.target;
	if (!input.matches?.('[data-argo-setup-file]')) return;
	const file = input.files[0];
	const form = input.form;
	const status = form.querySelector('[data-argo-setup-status]');
	const submit = form.querySelector('button[type=submit]');
	form.toggleAttribute('data-argo-setup-pending', Boolean(file));
	submit.disabled = Boolean(file);
	if (!file) return;
	status.textContent = 'Loading setup…';
	const isCurrent = () => form.isConnected && input.files[0] === file;
	try {
		if (file.size > maxSetupBytes) throw new Error('Setup file too large');
		const fields = setupFields(JSON.parse(await file.text()));
		if (!isCurrent()) return;
		for (const [name, value] of Object.entries(fields)) {
			form.elements.namedItem(name).value = value;
		}
		// A token entered for a different server must never follow an import.
		form.elements.namedItem('token').value = '';
		status.textContent = 'Setup loaded. Review the destination before saving.';
	} catch {
		if (isCurrent()) {
			status.textContent = 'Could not read this setup file. Choose the JSON file from your platform team.';
		}
	} finally {
		if (isCurrent()) {
			delete form.dataset.argoSetupPending;
			submit.disabled = false;
		}
	}
}

export function holdArgoSetupSubmit(event) {
	if (event.target.matches?.('[data-argo-setup-pending]')) {
		event.preventDefault();
		event.stopImmediatePropagation();
	}
}
