export const timeZoneOptions = ['UTC', ...(Intl.supportedValuesOf?.('timeZone') ?? [])].map(
  (value) => ({ value }),
);
