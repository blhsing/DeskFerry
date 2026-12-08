package com.blhsing.deskferry.home;

import android.content.ContentProvider;
import android.content.ContentValues;
import android.content.Context;
import android.database.Cursor;
import android.database.MatrixCursor;
import android.net.Uri;
import android.os.ParcelFileDescriptor;
import android.provider.OpenableColumns;
import android.webkit.MimeTypeMap;
import java.io.File;
import java.io.FileNotFoundException;
import java.io.IOException;
import java.util.List;
import java.util.Locale;

/**
 * Serves, read-only, the files and images of copies pushed by the Work PC, which
 * {@link ClipboardAssembly} saves under {@code cacheDir/clipboard}. The provider is not exported:
 * apps reach a file only through the URI grant the clipboard gives the app that pastes it.
 * (The app uses no AndroidX, so this stands in for its FileProvider.)
 */
public final class ClipboardFileProvider extends ContentProvider {
    static final String ROOT_DIR = "clipboard";

    static String authority(Context context) {
        return context.getPackageName() + ".clipboard";
    }

    /** The folder of the copy folders. */
    static File root(Context context) {
        return new File(context.getCacheDir(), ROOT_DIR);
    }

    /** The content URI of a file under {@link #root}. */
    static Uri uriFor(Context context, File file) throws IOException {
        String base = root(context).getCanonicalPath() + File.separator;
        String path = file.getCanonicalPath();
        if (!path.startsWith(base)) throw new IOException("not a clipboard file");
        Uri.Builder builder = new Uri.Builder().scheme("content").authority(authority(context));
        for (String segment : path.substring(base.length()).split(java.util.regex.Pattern.quote(File.separator))) {
            builder.appendPath(segment);
        }
        return builder.build();
    }

    @Override
    public boolean onCreate() {
        return true;
    }

    private File fileFor(Uri uri) throws FileNotFoundException {
        Context context = getContext();
        List<String> segments = uri.getPathSegments();
        if (context == null || segments.isEmpty()) throw new FileNotFoundException(uri.toString());
        try {
            File root = root(context);
            File file = root;
            for (String segment : segments) {
                if (segment.isEmpty() || segment.equals(".") || segment.equals("..") || segment.indexOf('/') >= 0
                        || segment.indexOf('\\') >= 0) {
                    throw new FileNotFoundException(uri.toString());
                }
                file = new File(file, segment);
            }
            String base = root.getCanonicalPath() + File.separator;
            if (!file.getCanonicalPath().startsWith(base) || !file.isFile()) throw new FileNotFoundException(uri.toString());
            return file;
        } catch (IOException ex) {
            throw new FileNotFoundException(uri.toString());
        }
    }

    /** The file's MIME type: the platform's table first, then the app's own. */
    static String mimeType(String name) {
        int dot = name.lastIndexOf('.');
        if (dot >= 0) {
            String type = MimeTypeMap.getSingleton().getMimeTypeFromExtension(name.substring(dot + 1).toLowerCase(Locale.ROOT));
            if (type != null && !type.isEmpty()) return type;
        }
        return ClipboardAssembly.mimeForName(name);
    }

    @Override
    public String getType(Uri uri) {
        String name = uri.getLastPathSegment();
        return name == null ? null : mimeType(name);
    }

    @Override
    public Cursor query(Uri uri, String[] projection, String selection, String[] selectionArgs, String sortOrder) {
        File file;
        try {
            file = fileFor(uri);
        } catch (FileNotFoundException ex) {
            return null;
        }
        String[] columns = projection == null
                ? new String[]{OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE}
                : projection;
        MatrixCursor cursor = new MatrixCursor(columns, 1);
        Object[] row = new Object[columns.length];
        for (int i = 0; i < columns.length; i++) {
            if (OpenableColumns.DISPLAY_NAME.equals(columns[i])) row[i] = file.getName();
            else if (OpenableColumns.SIZE.equals(columns[i])) row[i] = file.length();
        }
        cursor.addRow(row);
        return cursor;
    }

    @Override
    public ParcelFileDescriptor openFile(Uri uri, String mode) throws FileNotFoundException {
        if (mode != null && !"r".equals(mode)) throw new SecurityException("clipboard files are read-only");
        return ParcelFileDescriptor.open(fileFor(uri), ParcelFileDescriptor.MODE_READ_ONLY);
    }

    @Override
    public Uri insert(Uri uri, ContentValues values) {
        throw new UnsupportedOperationException("clipboard files are read-only");
    }

    @Override
    public int delete(Uri uri, String selection, String[] selectionArgs) {
        throw new UnsupportedOperationException("clipboard files are read-only");
    }

    @Override
    public int update(Uri uri, ContentValues values, String selection, String[] selectionArgs) {
        throw new UnsupportedOperationException("clipboard files are read-only");
    }
}
