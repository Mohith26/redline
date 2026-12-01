import { render, screen } from '@testing-library/react';
import { describe, it, expect } from 'vitest';
import { DiffView } from './DiffView';

const patch = `diff --git a/src/api/main.go b/src/api/main.go
index 625ae68..1d9d005 100644
--- a/src/api/main.go
+++ b/src/api/main.go
@@ -25,7 +25,7 @@ func env(k, def string) string {
 	var lastErr error
-	for i := 0; i < 3; i++ {
+	for i := 0; i < 1; i++ {
 		resp, err := httpClient.Get(storeURL + path)
`;

describe('DiffView', () => {
  it('splits files and counts changes', () => {
    render(<DiffView patch={patch} />);
    expect(screen.getAllByTestId('diff-file')).toHaveLength(1);
    expect(screen.getByText('src/api/main.go')).toBeInTheDocument();
    expect(screen.getByText('+1')).toBeInTheDocument();
    expect(screen.getByText('-1')).toBeInTheDocument();
  });
});

// fix.patch as the engine writes it: a plain unified diff with no
// "diff --git" line. The --- and +++ headers name the file; they are not
// changed lines.
const plain = `
--- a/src/back/server.js
+++ b/src/back/server.js
@@ -12,7 +12,10 @@
     busy += 1;
-  return new Promise((resolve) => waiting.push(resolve));
+  if (waiting.length < SLOTS) {
+    waiting.push(new Promise((resolve) => resolve()));
+  }
+  return waiting.shift();
 }
`;

describe('DiffView plain unified diff', () => {
  it('reads the file name from the headers and does not count them', () => {
    render(<DiffView patch={plain} />);
    expect(screen.getAllByTestId('diff-file')).toHaveLength(1);
    expect(screen.getByText('src/back/server.js')).toBeInTheDocument();
    expect(screen.getByText('+4')).toBeInTheDocument();
    expect(screen.getByText('-1')).toBeInTheDocument();
  });
});
