package staticanalysis

import "strings"

func (index typeSourceIndex) resolveJava(source analyzedSource, owner, name string) (typeIdentity, bool) {
	if typeScalar(Java, name) {
		return typeIdentity{}, true
	}
	scope := index.scope(source)
	first, rest, qualified := strings.Cut(name, ".")
	lookup := func(name string) (typeIdentity, bool) {
		if index.javaDeclarationPresent(scope, name) {
			return index.find(scope, name)
		}
		if javaPlatformType(name) {
			return typeIdentity{scope, name}, true
		}
		return typeIdentity{}, false
	}
	pkg := source.metrics.packageName
	for enclosing := owner; enclosing != pkg && enclosing != ""; {
		prefix := javaTypeStem(enclosing)
		if index.javaDeclarationPresent(scope, prefix+"."+first) {
			return index.find(scope, prefix+"."+name)
		}
		at := strings.LastIndexByte(enclosing, '.')
		if at < 0 {
			break
		}
		enclosing = enclosing[:at]
	}
	if imported, exists := source.metrics.typeAliases[first]; exists {
		if qualified {
			imported += "." + rest
		}
		return lookup(imported)
	}
	if index.javaDeclarationPresent(scope, javaQualifiedName(pkg, first)) {
		return index.find(scope, javaQualifiedName(pkg, name))
	}
	if qualified {
		if id, found := lookup(name); found {
			return id, true
		}
	}
	candidate, _ := lookup("java.lang." + name)
	for key, namespace := range source.metrics.typeAliases {
		if !strings.HasPrefix(key, "namespace:") {
			continue
		}
		id, found := lookup(namespace + "." + name)
		if !found {
			if index.javaDeclarationPresent(scope, namespace+"."+name) {
				return typeIdentity{}, false
			}
			continue
		}
		if candidate.name != "" && candidate != id {
			return typeIdentity{}, false
		}
		candidate = id
	}
	return candidate, candidate.name != ""
}

func (index typeSourceIndex) javaDeclarationPresent(scope, name string) bool {
	_, exists := index.javaNames[typeIdentity{scope, javaTypeStem(name)}]
	return exists
}

// These platform types have stable names across supported Java releases.
func javaPlatformType(name string) bool {
	switch name {
	case "java.lang.Object", "java.lang.String", "java.lang.CharSequence", "java.lang.StringBuilder", "java.lang.StringBuffer",
		"java.lang.Class", "java.lang.Enum", "java.lang.Number", "java.lang.Iterable", "java.lang.Comparable", "java.lang.Cloneable",
		"java.lang.Boolean", "java.lang.Byte", "java.lang.Short", "java.lang.Integer", "java.lang.Long", "java.lang.Float",
		"java.lang.Double", "java.lang.Character", "java.lang.Void", "java.lang.Runnable", "java.lang.Thread",
		"java.lang.Throwable", "java.lang.Exception", "java.lang.RuntimeException", "java.lang.Error",
		"java.lang.IllegalArgumentException", "java.lang.IllegalStateException", "java.lang.NullPointerException",
		"java.lang.UnsupportedOperationException", "java.lang.InterruptedException", "java.lang.ArithmeticException",
		"java.lang.IndexOutOfBoundsException", "java.lang.ClassCastException", "java.lang.ReflectiveOperationException",
		"java.lang.ClassNotFoundException", "java.lang.AutoCloseable", "java.lang.Override", "java.lang.Deprecated",
		"java.lang.SuppressWarnings", "java.lang.FunctionalInterface",
		"java.io.IOException", "java.io.UncheckedIOException", "java.io.FileNotFoundException", "java.io.File",
		"java.io.InputStream", "java.io.OutputStream", "java.io.Reader", "java.io.Writer", "java.io.Serializable", "java.io.Closeable",
		"java.math.BigDecimal", "java.math.BigInteger",
		"java.time.Instant", "java.time.Duration", "java.time.LocalDate", "java.time.LocalDateTime", "java.time.LocalTime",
		"java.time.OffsetDateTime", "java.time.ZonedDateTime", "java.time.ZoneId", "java.time.ZoneOffset",
		"java.util.Collection", "java.util.List", "java.util.Set", "java.util.Map", "java.util.Map.Entry", "java.util.Queue",
		"java.util.Deque", "java.util.ArrayList", "java.util.LinkedList", "java.util.HashSet", "java.util.HashMap",
		"java.util.LinkedHashSet", "java.util.LinkedHashMap", "java.util.TreeSet", "java.util.TreeMap", "java.util.SortedMap",
		"java.util.SortedSet", "java.util.Iterator", "java.util.Optional", "java.util.Comparator", "java.util.UUID",
		"java.util.Date", "java.util.Locale", "java.util.regex.Pattern", "java.util.regex.Matcher", "java.util.stream.Stream",
		"java.util.concurrent.Future", "java.util.concurrent.CompletableFuture", "java.util.concurrent.Callable",
		"java.util.function.Predicate", "java.util.function.Function", "java.util.function.Supplier", "java.util.function.Consumer",
		"java.util.function.BiPredicate", "java.util.function.BiFunction", "java.util.function.BiConsumer",
		"java.util.function.UnaryOperator", "java.util.function.BinaryOperator", "java.util.function.BooleanSupplier":
		return true
	}
	return false
}
