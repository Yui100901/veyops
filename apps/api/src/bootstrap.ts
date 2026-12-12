import 'reflect-metadata';
import './core/config';
import { NestFactory } from '@nestjs/core';
import { ValidationPipe, type RawBodyRequest } from '@nestjs/common';
import { NestExpressApplication } from '@nestjs/platform-express';
import { DocumentBuilder, SwaggerModule } from '@nestjs/swagger';
import cookieParser from 'cookie-parser';
import { json, type NextFunction, type Request, type Response } from 'express';
import helmet from 'helmet';
import { existsSync } from 'node:fs';
import { resolve } from 'node:path';
import { AppModule } from './app.module';
import { ApiExceptionFilter, ApiResponseInterceptor } from './core/http';
import { workspaceRoot } from './core/config';
import { appVersion } from './core/version';

export function configureApp(app: NestExpressApplication) {
  app.disable('x-powered-by');
  // The co-located gateway replaces forwarded headers with the direct client address.
  if (process.env.TS_BEHIND_GO_GATEWAY === 'true') app.set('trust proxy', 'loopback');
  app.use(
    helmet({
      contentSecurityPolicy: {
        directives: {
          // The app can be served over HTTP on a LAN without a TLS proxy.
          upgradeInsecureRequests: process.env.COOKIE_SECURE === 'true' ? [] : null,
        },
      },
    }),
  );
  app.use(cookieParser());
  const graphWebhookJson = json({
    limit: '1mb',
    inflate: false,
    verify: (request, _response, body) => {
      (request as RawBodyRequest<Request>).rawBody = body;
    },
  });
  // Nest still installs its default parser for all other routes.
  app.use('/api/v1/graph-webhooks', (request: Request, response: Response, next: NextFunction) =>
    graphWebhookJson(request, response, next),
  );
  // UTF-8 reference text can expand up to sixfold when JSON escaped. Limit this explicit upload only.
  const configFileJson = json({ limit: '1600kb', inflate: false });
  app.use('/api/v1/config-files/previews', (req: Request, res: Response, next: NextFunction) =>
    configFileJson(req, res, next),
  );
  app.setGlobalPrefix('api/v1');
  app.useGlobalPipes(
    new ValidationPipe({ whitelist: true, forbidNonWhitelisted: true, transform: true }),
  );
  app.useGlobalFilters(new ApiExceptionFilter());
  app.useGlobalInterceptors(new ApiResponseInterceptor());
}
export async function createApp() {
  const app = await NestFactory.create<NestExpressApplication>(AppModule, { rawBody: true });
  configureApp(app);
  // Swagger is available only during local development. No production auth bypass.
  if (process.env.NODE_ENV !== 'production') {
    const document = SwaggerModule.createDocument(
      app,
      new DocumentBuilder()
        .setTitle('veyops API')
        .setDescription('接口用法见 docs/API.md')
        .setVersion(appVersion)
        .addCookieAuth('veyops_session')
        .build(),
    );
    SwaggerModule.setup('api/docs', app, document);
  }
  const web = resolve(workspaceRoot, 'apps/web/dist');
  if (existsSync(web)) app.useStaticAssets(web);
  app.enableShutdownHooks();
  return app;
}
