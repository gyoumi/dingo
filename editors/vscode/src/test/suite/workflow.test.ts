import * as assert from 'assert';
import * as vscode from 'vscode';
import {
	getExamplePath,
	openDocument,
	waitForLSP,
	findTextPosition,
	sleep,
} from './helpers';

suite('Dingo LSP Workflow Providers', () => {
	let document: vscode.TextDocument;

	suiteSetup(async function () {
		this.timeout(30000);
		await waitForLSP(10000);
		document = await openDocument(getExamplePath('101_combined/showcase.dingo'));
		await sleep(2000);
	});

	test('completion, definition, symbols, formatting, and code actions respond', async function () {
		this.timeout(30000);

		const fmtPos = findTextPosition(document, 'fmt.Println');
		assert.ok(fmtPos, 'Should find fmt.Println');
		const completion = await vscode.commands.executeCommand<vscode.CompletionList>(
			'vscode.executeCompletionItemProvider',
			document.uri,
			fmtPos!.translate(0, 'fmt.'.length),
			'.'
		);
		assert.ok(completion.items.some(item => item.label === 'Println'), 'fmt. completion should include Println');

		const demoPos = findTextPosition(document, 'demo()');
		assert.ok(demoPos, 'Should find demo() call');
		const definitions = await vscode.commands.executeCommand<vscode.Location[]>(
			'vscode.executeDefinitionProvider',
			document.uri,
			demoPos!
		);
		assert.ok(definitions.length > 0, 'definition provider should resolve demo');
		assert.ok(definitions.some(loc => loc.uri.fsPath.endsWith('showcase.dingo')), 'definition should point to Dingo source');

		const symbols = await vscode.commands.executeCommand<vscode.DocumentSymbol[]>(
			'vscode.executeDocumentSymbolProvider',
			document.uri
		);
		assert.ok(symbols.some(sym => sym.name === 'Status'), 'document symbols should include enum Status');
		assert.ok(symbols.some(sym => sym.name === 'demo'), 'document symbols should include function demo');

		const edits = await vscode.commands.executeCommand<vscode.TextEdit[]>(
			'vscode.executeFormatDocumentProvider',
			document.uri,
			{ tabSize: 4, insertSpaces: true }
		);
		assert.ok(Array.isArray(edits), 'formatting provider should return an edit array');

		const codeActions = await vscode.commands.executeCommand<(vscode.CodeAction | vscode.Command)[]>(
			'vscode.executeCodeActionProvider',
			document.uri,
			new vscode.Range(0, 0, document.lineCount, 0)
		);
		assert.ok(Array.isArray(codeActions), 'code action provider should return an action array');
	});

	test('close and reopen keeps LSP providers responsive', async function () {
		this.timeout(30000);

		await vscode.commands.executeCommand('workbench.action.closeActiveEditor');
		document = await openDocument(getExamplePath('101_combined/showcase.dingo'));
		await sleep(1000);

		const hoverPos = findTextPosition(document, 'userLang ??');
		assert.ok(hoverPos, 'Should find null coalescing operator');
		const hovers = await vscode.commands.executeCommand<vscode.Hover[]>(
			'vscode.executeHoverProvider',
			document.uri,
			hoverPos!.translate(0, 'userLang '.length)
		);
		assert.ok(hovers.length > 0, 'hover provider should respond after reopen');
	});
});
