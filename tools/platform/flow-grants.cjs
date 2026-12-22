async function authorize({ get, call, post }, project, terms) {
  const path = 'projects/' + project + '/resources/grants';
  const body = { terms: { subjectId: (await get('auth/me')).id, ...terms } };
  const { stamp } = await call('POST', path + '/preview', body, 200);
  return post(path, { ...body, stamp });
}
module.exports = { authorize };
