// Zmiana profilu wraca do jego domyślnego regionu.
document.querySelector('#scope select').addEventListener('change', (e) => {
  e.target.form.region.value = '';
  e.target.form.submit();
});
