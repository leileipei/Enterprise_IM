/// Sanitized summaries of storage worker errors for diagnostics.
///
/// Only the fixed StateError vocabulary thrown by the storage worker and the
/// error runtime type may cross the isolate boundary as text: an arbitrary
/// error message can quote decrypted plaintext (for example a failed JSON
/// decode of a corrupted record), which must never reach a diagnostic sink.
String sanitizeStoreError(Object? error) {
  if (error == null) return 'Null';
  if (error is StateError &&
      const {
        'stale',
        'conflict',
        'gap',
        'missing',
        'invalid',
        'gap or scope',
      }.contains(error.message))
    return 'StateError(${error.message})';
  return error.runtimeType.toString();
}