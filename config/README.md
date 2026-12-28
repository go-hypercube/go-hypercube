# Standalone configuration loader

The loader supplies values only when application code explicitly calls it.
Services and app.New accept typed options and never read named settings.
Map loaded values into those options in application code. Environment variables
in runnable examples are conventions owned by those examples.
