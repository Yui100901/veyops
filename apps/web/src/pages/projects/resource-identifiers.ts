export const projectResourceIdentifier = {
  pattern: '[a-z0-9][a-z0-9\\-]{0,62}',
  maxLength: 63,
  hint: '1 至 63 个字符，以小写英文字母或数字开头，可使用短横线。推荐使用 core-api 这样的标识。',
};
