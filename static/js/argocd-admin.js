document.addEventListener('invalid', ({ target: field }) => {
	if (field.matches?.('[data-argo-https-endpoint]') && field.validity.patternMismatch) {
		field.setCustomValidity(field.title)
	}
}, true)

document.addEventListener('input', ({ target: field }) => {
	if (field.matches?.('[data-argo-https-endpoint]')) {
		field.setCustomValidity('')
	}
	const errorID = field.dataset?.argoFieldError
	if (!errorID) return

	const descriptions = field.getAttribute('aria-describedby')?.split(/\s+/) ?? []
	const help = descriptions.filter(id => id !== errorID).join(' ')
	if (help) field.setAttribute('aria-describedby', help)
	else field.removeAttribute('aria-describedby')

	field.removeAttribute('aria-invalid')
	field.classList.remove('input-error')
	delete field.dataset.argoFieldError
	document.getElementById(errorID)?.remove()
})
