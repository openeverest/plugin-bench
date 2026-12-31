/**
 * Providers whose Instances are PostgreSQL servers. provider-cloudnative-pg and
 * provider-percona-postgresql are the names these providers registered before
 * they dropped the "provider-" prefix (openeverest/openeverest#4189); they can
 * be dropped after GA.
 */
export const postgresProviders = [
  'cloudnative-pg', 'provider-cloudnative-pg', 'percona-postgresql', 'provider-percona-postgresql',
] as const;
